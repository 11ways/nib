package engine

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// acl is path's access control list as getfacl prints it.
func acl(t *testing.T, path string) string {
	t.Helper()
	out, err := exec.Command("getfacl", "-cpE", path).Output()
	if err != nil {
		t.Skip("getfacl: ", err)
	}
	return strings.Join(strings.Fields(string(out)), " ")
}

func setACL(t *testing.T, args ...string) {
	t.Helper()
	if out, err := exec.Command("setfacl", args...).CombinedOutput(); err != nil {
		t.Skipf("setfacl: %v %s", err, out)
	}
}

// The group bits of a file with an ACL are its mask, so a replacement with those bits and no ACL would give the group what a named user had.
func TestAnEditKeepsWhoMayAccessTheFile(t *testing.T) {
	f := newFixture(t)
	f.put("a.txt", "a\n")
	if err := os.Chmod(f.path("a.txt"), 0o640); err != nil {
		t.Fatal(err)
	}
	setACL(t, "-m", "u:daemon:rw", f.path("a.txt"))
	before := acl(t, f.path("a.txt"))
	if !strings.Contains(before, "user:daemon:rw- group::r-- mask::rw-") {
		t.Fatal(before)
	}
	f.edit("a.txt", "PUT 1:\n+A")
	if after := acl(t, f.path("a.txt")); after != before {
		t.Errorf("after an edit %s, before it %s", after, before)
	}
	f.edit("a.txt", "CP copy.txt")
	f.edit("a.txt", "MV moved.txt")
	for _, name := range []string{"copy.txt", "moved.txt"} {
		if after := acl(t, f.path(name)); after != before {
			t.Errorf("%s has %s, its source %s", name, after, before)
		}
	}
	// A folder's default list is for files made in it, not for one that was there without a list; a new file gets it as from any program.
	f.put("shared/old.txt", "a\n")
	if err := os.Chmod(f.path("shared/old.txt"), 0o600); err != nil {
		t.Fatal(err)
	}
	setACL(t, "-d", "-m", "u:daemon:rw,o::-", f.path("shared"))
	before = acl(t, f.path("shared/old.txt"))
	f.edit("shared/old.txt", "PUT 1:\n+A")
	if after := acl(t, f.path("shared/old.txt")); after != before {
		t.Errorf("after an edit %s, before it %s", after, before)
	}
	if _, err := f.engine.Write(f.ctx, "shared/new.txt", "a\n", ""); err != nil {
		t.Fatal(err)
	}
	f.put("shared/plain.txt", "a\n")
	if err := os.Remove(f.path("shared/plain.txt")); err != nil {
		t.Fatal(err)
	}
	plain, err := os.OpenFile(f.path("shared/plain.txt"), os.O_CREATE|os.O_WRONLY, 0o666)
	if err != nil {
		t.Fatal(err)
	}
	plain.Close()
	if made, want := acl(t, f.path("shared/new.txt")), acl(t, f.path("shared/plain.txt")); made != want {
		t.Errorf("a new file has %s, one made by any program %s", made, want)
	}
}
