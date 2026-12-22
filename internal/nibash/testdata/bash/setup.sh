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
