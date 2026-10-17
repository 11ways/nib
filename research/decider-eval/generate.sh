#!/usr/bin/env bash
# Runs real commands, some on scratch copies with one injected fault, and stores their output as cases/<name>.out.gz.
# Usage: generate.sh [name...]; with no names every case runs. Scratch copies live in $WORK (default /tmp/deval/work).
set -u
HERE=$(cd "$(dirname "$0")" && pwd)
NIB=$(cd "$HERE/../.." && pwd)
ZEMBLE=$HOME/projects/external/zemble
ZENIT=$HOME/projects/zenit-workspace/zenit
WORK=${WORK:-/tmp/deval/work}
OUT=$HERE/cases
mkdir -p "$OUT" "$WORK"

# store NAME CMD... runs CMD with stderr folded in, writes the gzipped output and prints its size and exit.
store() {
	local name=$1
	shift
	local tmp=$WORK/$name.out
	"$@" >"$tmp" 2>&1
	local code=$?
	gzip -9c "$tmp" >"$OUT/$name.out.gz"
	printf '%-22s exit %3d  %6d lines %8d bytes\n' "$name" "$code" "$(wc -l <"$tmp")" "$(wc -c <"$tmp")"
}

# nibcopy DIR makes a clean copy of nib's committed tree with node_modules linked.
nibcopy() {
	rm -rf "$1" && mkdir -p "$1"
	git -C "$NIB" archive HEAD | tar -x -C "$1"
	ln -s "$HOME/projects/nib/node_modules" "$1/node_modules"
}

zemblecopy() {
	rm -rf "$1" && mkdir -p "$1"
	git -C "$ZEMBLE" archive HEAD | tar -x -C "$1"
}

# shcopy DIR copies mvdan.cc/sh from the module cache, whose verbose tests print thousands of lines.
shcopy() {
	rm -rf "$1"
	cp -r "$HOME/go/pkg/mod/mvdan.cc/sh/v3@v3.14.1" "$1" && chmod -R u+w "$1"
}

case_go_test_v_sh() {
	local d=$WORK/sh-fail
	shcopy "$d"
	cat >>"$d/pattern/pattern_test.go" <<'EOF'

func TestRegexpQuotesBrackets(t *testing.T) {
	got, _ := Regexp(`[!a]`, 0)
	if want := `[^a]x`; got != want {
		t.Errorf("Regexp([!a]) = %q, want %q", got, want)
	}
}
EOF
	(cd "$d" && store go-test-v-sh go test -count=1 -v ./expand/ ./pattern/ ./shell/)
}

case_go_test_v_huge() {
	local d=$WORK/sh-huge
	shcopy "$d"
	cat >>"$d/syntax/quote_test.go" <<'EOF'

func TestQuoteKeepsTabs(t *testing.T) {
	got, err := Quote("a\tb", LangBash)
	if err != nil || got != "'a\tb'" {
		t.Errorf("Quote(tab) = %q, %v; want a single-quoted tab", got, err)
	}
}
EOF
	# Its tests print three NUL bytes, and a NUL makes the harness's single sink entry binary; real nibash shows it as text.
	(cd "$d" && store go-test-v-huge sh -c "go test -count=1 -v ./syntax/ 2>&1 | tr '\\000' ' '")
}

case_go_test_panic() {
	local d=$WORK/sh-panic
	shcopy "$d"
	cat >>"$d/expand/braces_test.go" <<'EOF'

func TestBracesOfEmptyWord(t *testing.T) {
	var words []*syntax.Word
	if got := Braces(words[0]); len(got) != 1 {
		t.Fatalf("Braces(empty) gave %d words", len(got))
	}
}
EOF
	(cd "$d" && store go-test-panic go test -count=1 -v ./expand/ ./pattern/ ./shell/)
}

case_go_test_timeout() {
	local d=$WORK/sh-timeout
	shcopy "$d"
	cat >>"$d/shell/expand_test.go" <<'EOF'

func TestFieldsWaitsForReader(t *testing.T) {
	done := make(chan struct{})
	<-done
}
EOF
	(cd "$d" && store go-test-timeout go test -count=1 -v -timeout 30s ./expand/ ./pattern/ ./shell/)
}

case_git_blame() {
	(cd "$ZEMBLE" && store git-blame git blame --date=short src/zemble/daemon/server.py)
}

case_go_build_x() {
	local d=$WORK/nib-build
	nibcopy "$d"
	perl -0pi -e 's/(func cmpScore\(a, b float64\) int \{)/$1\n\tvar unused string = 3\n/' "$d/internal/decider/openrouter.go"
	(cd "$d" && GOCACHE=$WORK/gocache-empty store go-build-x go build -x ./...)
}


case_pytest_v_fail() {
	local d=$WORK/zemble-pytest
	zemblecopy "$d"
	cat >>"$d/tests/test_chunker.py" <<'EOF'


def test_chunk_boundaries_keep_decorators():
    lines = ["@dataclass", "class A:", "    x: int"]
    start = lines.index("class A:")
    assert start == 0, f"chunk starts at line {start}, expected the decorator line"
EOF
	(cd "$d" && store pytest-v-fail "$ZEMBLE/.venv/bin/python" -m pytest -v -p no:cacheprovider tests/test_chunker.py tests/test_cache.py tests/test_files.py tests/test_file_walker.py tests/test_git.py tests/test_dedup.py tests/test_dedup_shapes.py)
}

case_pytest_two_fail() {
	local d=$WORK/zemble-pytest2
	zemblecopy "$d"
	cat >>"$d/tests/test_files.py" <<'EOF'


def test_extension_map_covers_kotlin():
    exts = {".java": "java", ".py": "python"}
    assert exts.get(".kt") == "kotlin"
EOF
	cat >>"$d/tests/test_dedup_shapes.py" <<'EOF'


def test_shape_hash_is_order_free():
    import hashlib
    a = hashlib.sha1(b"ab").hexdigest()
    b = hashlib.sha1(b"ba").hexdigest()
    assert a == b, "shape hash depends on statement order"
EOF
	(cd "$d" && store pytest-two-fail "$ZEMBLE/.venv/bin/python" -m pytest -v -p no:cacheprovider tests/test_files.py tests/test_dedup.py tests/test_dedup_shapes.py tests/test_dedup_noise.py tests/test_chunker.py tests/test_cache.py)
}

case_ruff_all() {
	local d=$WORK/zemble-ruff
	zemblecopy "$d"
	perl -0pi -e 's/^(def .*?:\n)/$1    _ = undefined_helper_name\n/m' "$d/src/zemble/dedup/report.py"
	(cd "$d" && store ruff-all "$ZEMBLE/.venv/bin/ruff" check --no-cache --select ALL --output-format concise src/zemble)
}

case_git_log_stat() {
	(cd "$ZEMBLE" && store git-log-stat git log --stat --no-color -n 120)
}

case_git_log_zenit() {
	(cd "$ZENIT" && store git-log-zenit git log --no-color --format='%h %ad %s' --date=short -n 1500)
}

case_git_log_p() {
	(cd "$ZEMBLE" && store git-log-p git log -p --no-color -n 40 -- src/zemble/daemon/server.py)
}

case_rg_definition() {
	(cd "$HOME/go/pkg/mod/github.com/modelcontextprotocol/go-sdk@v1.8.0" && store rg-definition rg -n --no-heading --color never '^func ' .)
}

case_find_grammar() {
	(cd "$HOME/go/pkg/mod/github.com/odvcencio" && store find-grammar find . -name '*.go' -path '*grammars*')
}

case_pacman_query() {
	store pacman-query pacman -Q
}
case_count_setuid() {
	store count-setuid ls -la /usr/bin
}

case_count_commits() {
	(cd "$ZENIT" && store count-commits git log --no-color --format='%h %an %s' -n 1200)
}

case_systemd_units() {
	store systemd-units systemctl --no-pager --all list-units
}

case_git_diff_big() {
	(cd "$ZEMBLE" && store git-diff-big git diff --no-color HEAD~25 -- src/zemble/graph)
}

case_bun_install_missing() {
	local d=$WORK/bun-install
	rm -rf "$d" && mkdir -p "$d"
	cp "$NIB/package.json" "$d/"
	(cd "$d" && perl -pi -e 's/("dependencies": \{)/$1\n    "diff-sequences-nonexistent-pkg-zz": "^1.0.0",/' package.json && store bun-install-missing bun install --verbose)
}

case_javac_errors() {
	local d=$WORK/javac
	rm -rf "$d" && mkdir -p "$d/out"
	# Compiling a slice of zenit without its classpath floods missing-symbol errors; one file also assigns an int to a String.
	find "$ZENIT/src/server/java/be/elevenways/zenit/server/orm/migration" -name '*.java' | head -40 | xargs -I{} cp {} "$d/"
	perl -0pi -e 's/(\bclass\s+\w+[^{]*\{)/$1\n    private final String brokenField = 42;\n/' "$d/FixedMoneyMigration.java"
	(cd "$d" && store javac-errors javac -Xmaxerrs 5000 -d out ./*.java)
}

all=$(declare -F | awk '{print $3}' | grep '^case_' | sed 's/^case_//')
for name in ${@:-$all}; do
	"case_${name//-/_}"
done
