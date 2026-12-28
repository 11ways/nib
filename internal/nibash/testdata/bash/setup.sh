printf 'one\ntwo' > a.txt
printf 'three\nfour\n' > b.txt
printf 'foo\r\nbar\r\nbaz\r\n' > crlf.txt
printf '\xef\xbb\xbffoo\nbar\n' > bom.txt
printf 'foo\nca\xe9 foo\nend\n' > latin1.txt
printf 'x foo\n\0bin foo\nzz\n' > bin.dat
printf '' > empty.txt
printf 'foobar\nfoo\nget getAll\n"a" "b"\ncaf\xc3\xa9\n\xe2\x80\x9cfoo\xe2\x80\x9d x\nfoo\xe2\x80\x94bar\nimport a.Foo; // Foobar\nfunction foo() {\n[x] y\nab\naab\naaab\naaaab\n' > re.txt
seq 1 20 > n.txt
mkdir -p d/sub real; cp re.txt d/re.txt; printf 'x\0foo\n' > d/bin; printf 'foo in link target\n' > real/t.txt; ln -s ../real d/link
printf 'foo sub\n' > d/sub/s.txt
cat > repo.sh <<'R'
export GIT_AUTHOR_NAME=A GIT_AUTHOR_EMAIL=a@b.c GIT_COMMITTER_NAME=A GIT_COMMITTER_EMAIL=a@b.c GIT_AUTHOR_DATE='2026-01-02T03:04:05Z' GIT_COMMITTER_DATE='2026-01-02T03:04:05Z' GIT_CONFIG_GLOBAL=/dev/null
mkdir repo; cd repo; git init -q -b main; mkdir src
printf 'alpha\nspill one\n' > src/a.go; printf 'beta\n' > b.txt; git add .; git commit -qm first
printf 'alpha\nspill two\nmore \n' > src/a.go; git commit -qam second
printf 'gamma\n' > b.txt; printf 'new\n' > new.txt
R
printf 'HOME=/h/k\0PATH=/bin:/usr/bin\0MSG=two\nlines\n\0EMPTY=\0\0last' > env.nul
mkdir nul; cp env.nul nul/a; printf 'one\ntwo\n' > nul/b; printf 'caf\xc3\xa9\0x\ny\0' > nul/c
