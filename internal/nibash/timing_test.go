package nibash

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestTimesPrintInBashsFormats(t *testing.T) {
	elapsed, user, sys := 83*time.Second+456789*time.Microsecond, 1500*time.Millisecond, 20*time.Millisecond
	for format, want := range map[string]string{
		timeFormat:               "\nreal\t1m23.456s\nuser\t0m1.500s\nsys\t0m0.020s",
		posixTimeFormat:          "real 83.45\nuser 1.50\nsys 0.02",
		"%R %0R %6R %9U %1lS %E": "83.456 83 83.456789 1.500000 0m0.0s 83.456",
		"%P%% took %":            "1.82% took %",
		"plain":                  "plain",
	} {
		if got, invalid := formatTimes(format, elapsed, user, sys); got != want || invalid != "" {
			t.Errorf("%q: %q %q, want %q", format, got, invalid, want)
		}
	}
	if _, invalid := formatTimes("%R %x", elapsed, user, sys); invalid != "x" {
		t.Errorf("an invalid character: %q", invalid)
	}
}

var timesPrinted = regexp.MustCompile(`(?m)^(real|user|sys)\t(\d+)m([\d.]+)s$`)

// times are the seconds out says each took.
func times(t *testing.T, out string) map[string]float64 {
	t.Helper()
	got := map[string]float64{}
	for _, m := range timesPrinted.FindAllStringSubmatch(out, -1) {
		minutes, _ := strconv.ParseFloat(m[2], 64)
		seconds, _ := strconv.ParseFloat(m[3], 64)
		got[m[1]] = 60*minutes + seconds
	}
	if len(got) != 3 {
		t.Fatalf("no times in:\n%s", out)
	}
	return got
}

func TestTimeCountsTheProcessorTimeOfWhatRanUnderItOnly(t *testing.T) {
	const burn = `awk 'BEGIN { for (i = 0; i < 6000000; i++) x += i }'`
	f := newFixture(t, map[string]string{"a.txt": "one\ntwo\n"})
	for command, busy := range map[string]bool{
		"time " + burn:                                        true,
		"time sh -c \"" + burn + "\"":                         true,
		"time { " + burn + "; true; }":                        true,
		"time true | " + burn + " | cat":                      true,
		"time (" + burn + ")":                                 true,
		"time sleep 0.05":                                     false,
		burn + "; time sleep 0.05":                            false,
		burn + " | (sleep 0.6; time sleep 0.05)":              false,
		burn + " & time sleep 0.05; wait":                     false,
		"time x=$(" + burn + ")":                              true,
		"time { time sleep 0.01; } 2>/dev/null; time " + burn: true,
	} {
		got := times(t, f.quiet(command))
		if (got["user"]+got["sys"] > 0.1) != busy || got["user"]+got["sys"] > 1.5*got["real"]+0.05 {
			t.Errorf("%s: %v", command, got)
		}
	}
}

func TestTimeIsBashsOtherwise(t *testing.T) {
	f := newFixture(t, map[string]string{"a.txt": "one\ntwo\n"})
	// The times go to standard error, so a redirect of it takes them, and a pipe or a substitution does not.
	expect(t, withoutNotes(f.run("{ time sleep 0.01; } 2> t.txt; echo done | cat; x=$( { time true; } 2>/dev/null ); echo \"=$x=\"")), "done\n==")
	if data, _ := os.ReadFile(filepath.Join(f.directory, "t.txt")); !strings.HasPrefix(string(data), "\nreal\t0m0.0") {
		t.Errorf("the redirected times: %q", data)
	}
	// $? and the status under set -e are the command's, a failure's times print too, and an empty TIMEFORMAT prints none.
	expect(t, withoutNotes(f.run("TIMEFORMAT=; time (exit 3); echo $?; ! time false; echo $?; time false | true; echo $? ${PIPESTATUS[*]}")), "3\n0\n0 1 0")
	if out := f.run("set -e; TIMEFORMAT='took %0R'; time sh -c 'exit 4'; echo never"); out != "took 0\n[exit 4: sh]" {
		t.Errorf("under set -e: %q", out)
	}
	if out := f.run("TIMEFORMAT='%R %x'; time true"); out != "nibash: TIMEFORMAT: `x': invalid format character" {
		t.Errorf("an invalid format: %q", out)
	}
	if out := f.run("TIMEFORMAT=%1R; time sleep 0.2; env | grep -c NIBASH"); !strings.HasPrefix(out, "0.2\n0") {
		t.Errorf("got %q", out)
	}
	// What nib runs in itself has no time of its own, which the call says.
	if out := f.run("time cat a.txt"); !strings.HasSuffix(out, "\n[time: user and sys leave out cat, which ran inside nib; /usr/bin/cat would be timed whole]") {
		t.Errorf("nib's own cat: %s", out)
	}
}
