package interp

import (
	"strconv"
	"strings"

	"github.com/11ways/nib/internal/platform"
)

// mask is the file mode creation mask the shell's files and programs get.
func (r *Runner) mask() int {
	if r.umask >= 0 {
		return r.umask
	}
	return platform.Umask
}

// umaskBuiltin prints or sets the shell's mask, in octal or in chmod's symbols.
func (r *Runner) umaskBuiltin(args []string) (exit exitStatus) {
	symbolic, reusable := false, false
	fp := flagParser{remaining: args}
	for fp.more() {
		switch flag := fp.flag(); flag {
		case "-S":
			symbolic = true
		case "-p":
			reusable = true
		default:
			r.errf("umask: %s: invalid option\n", flag)
			exit.code = 2
			return exit
		}
	}
	args = fp.args()
	if len(args) == 0 {
		shown := "0" + strconv.FormatInt(int64(r.mask()|0o1000), 8)[1:]
		if symbolic {
			shown = symbolicMask(r.mask())
		}
		if reusable {
			shown = "umask " + map[bool]string{true: "-S "}[symbolic] + shown
		}
		r.outf("%s\n", shown)
		return exit
	}
	mask, ok := parseMask(args[0], r.mask())
	if !ok {
		r.errf("umask: %s: invalid mask\n", args[0])
		exit.code = 1
		return exit
	}
	r.umask = mask
	if symbolic {
		r.outf("%s\n", symbolicMask(mask))
	}
	return exit
}

// symbolicMask is what a mask allows, as umask -S prints it.
func symbolicMask(mask int) string {
	var parts []string
	for i, who := range []string{"u", "g", "o"} {
		allowed := ^mask >> (6 - 3*i) & 7
		text := who + "="
		for bit, letter := range []string{"r", "w", "x"} {
			if allowed&(4>>bit) != 0 {
				text += letter
			}
		}
		parts = append(parts, text)
	}
	return strings.Join(parts, ",")
}

// parseMask reads a mask in octal, or in the symbols of what it is to allow, as u=rwx,go= or g-w, from the mask there is now.
func parseMask(text string, now int) (int, bool) {
	if text != "" && text[0] >= '0' && text[0] <= '9' {
		n, err := strconv.ParseUint(text, 8, 16)
		return int(n) & 0o777, err == nil && n <= 0o7777
	}
	allowed := ^now & 0o777
	for clause := range strings.SplitSeq(text, ",") {
		at := strings.IndexAny(clause, "=+-")
		if at < 0 {
			return 0, false
		}
		who := 0
		for _, letter := range clause[:at] {
			switch letter {
			case 'u':
				who |= 0o700
			case 'g':
				who |= 0o070
			case 'o':
				who |= 0o007
			case 'a':
				who |= 0o777
			default:
				return 0, false
			}
		}
		if at == 0 {
			who = 0o777
		}
		bits := 0
		for _, letter := range clause[at+1:] {
			switch letter {
			case 'r':
				bits |= 0o444
			case 'w':
				bits |= 0o222
			case 'x':
				bits |= 0o111
			default:
				return 0, false
			}
		}
		switch clause[at] {
		case '=':
			allowed = allowed&^who | bits&who
		case '+':
			allowed |= bits & who
		default:
			allowed &^= bits & who
		}
	}
	return ^allowed & 0o777, true
}
