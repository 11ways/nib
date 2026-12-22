# The shell's interpreter

`interp` and `expand` began as copies of the packages of those names in [mvdan/sh](https://github.com/mvdan/sh) v3.14.1
(BSD license, `LICENSE`), and `internal` of the two files of its internal package they use. nibash changes them where
bash does otherwise; the parser, `mvdan.cc/sh/v3/syntax`, and `pattern` are still the library's own.

The commit that added them is the unchanged copy but for import paths, so `git diff` against it shows every change, which
is also how to take up a later version of the library. `internal/nibash/testdata/bash` holds what they must do as bash
does.
