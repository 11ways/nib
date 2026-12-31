# Design: nib in Go, nibash, and named directories

Status: implemented. The design was revised after review (Fable, 2026-10-15: "sound with changes"; every finding is
addressed below and marked [Bn], [Mn], [mn] or [missing]); section 13 lists where the implementation departed from it,
and why.

## 1. Goals

1. **nibash**: nib's own shell tool. Models keep writing the bash they know. File lines that flow through nibash's own
   commands keep their origin (file, line, tag), so what the model finally sees carries `N:` edit anchors. Every other
   command is a real program on the real filesystem.
2. **Output shaped for the model** at the one place it reads output: color codes stripped, repeats collapsed, long
   output cut with the whole kept in a log, and the facts a model would otherwise ask for again (`lines 1-20 of 1,234`,
   `20 of 312 matches`).
3. **Named directories** (`~name/...`, zsh's syntax) so long paths cost a few tokens.
4. **One static binary** holding all of it plus the existing `read`, `grep`, `find`, `edit` and `write`, whose behavior
   does not change.

Non-goals: emulating GNU tools byte for byte (section 5.3 makes it unnecessary); a virtual filesystem; permission
prompts (the user runs agents in bypass mode); a decision model (section 11).

Evidence, from 197k real shell calls (`research/bash-usage.ts`, `research/shell-then-edit.ts`):
- 52% of Claude Code's Bash calls only inspect files. `grep | head` alone is 41M characters, and `sed -n N,Mp` is 20.6k
  calls. `-n` is on 47.6k of 79.3k `grep` calls and 7.8k of 9.6k `rg` calls.
- About 39% of nib edits (Opus 5.5) follow a shell view of the same file. Each then costs a re-read (23% of nib edits)
  or fails (16%, a third of those refused as "never displayed").
- Files flow into a real program in only 338 of 118k pipelines.
- Over half of all shell output characters (203M of 364M) is program output, which only shaping reduces.

## 2. Language: Go

Verified against the sources by the review:
- **mvdan.cc/sh/v3 v3.14.1** (`interp`) runs bash with real processes. It has the extension points nibash needs:
  `ExecHandlers`, `CallHandler`, `OpenHandler`, `StatHandler` and `ReadDirHandler2`.
  - Pipelines are `os.Pipe()` pairs (`runner.go:501`).
  - `HandlerContext.Stdin` is an `*os.File` (`handler.go:72-76`).
  - Exec'd programs get `hc.Stdout` directly (`handler.go:154-156`).
  - `Run` keeps shell state between calls (`api.go:992-994`), and `Subshell` deep-copies variables (`api.go:1066-1100`).
  - Since 2026-12 the interpreter is nib's own copy, `internal/sh/interp` and `internal/sh/expand` (section 5.10); the
    parser, `syntax` and `pattern`, is still the library's.
- Tilde expansion asks the environment for `HOME <name>` before `user.Lookup` (`expand/expand.go:966-977`).
- **github.com/modelcontextprotocol/go-sdk v1.8.0** has:
  - `ServerSession.ListRoots`, `ServerSession.Elicit` and `RootsListChangedHandler`. These are deprecated by SEP-2577
    within a 12-month window, so `NIB_DIRECTORY` and the server's directory remain the lasting basis [m1].
  - A handler context that is cancelled on `notifications/cancelled` (`mcp/transport.go:252-271`).
- Go strings are bytes, so BOMs, CRLF and invalid UTF-8 survive untouched. xxHash32 is not in the standard library and
  the common package is 64-bit, so `internal/tag` implements it [m4].

**Rejected alternatives:**
- **Rust:** no embeddable bash interpreter that runs host programs, and its ripgrep crates do not reproduce rg's
  command-line behavior.
- **Zig:** no MCP SDK, regex engine or ignore-rule library.
- **TypeScript:** Bun can connect processes, but there is no embeddable bash interpreter to build on [m8].

`rg` stays a runtime dependency for `grep`, `find` and nibash's `grep -r`/`rg`. `git` stays optional.

## 3. Layout

```
cmd/nib/            main: server (default), setup, hook, --version
internal/tag/       file tag (oh-my-pi file_hash), pinned vectors
internal/js/        JavaScript string semantics (UTF-16 lengths, JS whitespace) that nib's output rules were defined with
internal/diff/      port of jsdiff's diffArrays, pinned against jsdiff on a corpus
internal/snapshots/ per-session versions, seen and known lines, remapping, shifted-line rescue
internal/patch/     patch language parser, pinned on a corpus that began as the TypeScript parser's answers
internal/names/     named directories: configuration, automatic names, expansion and display
internal/engine/    read, grep, find, edit, write
internal/nibash/    interpreter wiring, sessions, stage classification, record links, nib commands, the terminal sink, jobs, sandbox
internal/server/    MCP tools, descriptions, argument recovery and notes, roots, elicitation
internal/setup/     nib setup
internal/relay/     what a client starts: runs the server and starts another when it dies (section 8)
internal/hook/      the Read guard, and subagent records for nib's own tools (section 8)
internal/hookstate/ the hook's private state folder; agent records from hook to server
test/               the bun suites, black-box against the binary (section 9)
bench/              TypeScript, launching the binary
```

`src/*.ts` is deleted once the Go binary passes the conformance suite: one implementation, not two.

## 4. Port of the existing tools

Behavior is ported, not redesigned:
- **Diff:** `internal/diff` ports jsdiff's `diffArrays`, including its 1 s timeout, and is checked against jsdiff output
  on 400 random cases.
- **Strings:** text is held as Go strings. Where TypeScript counted UTF-16 code units (`maxLineLength`, column windows,
  `alike`, `changedSpan`), `internal/js` counts the same way. Where it counted bytes (`Buffer` sizes, limits), Go counts
  bytes.
- **Regexes:** the patch parser's one backreference and the outline's one lookahead (`#(?![[!]|include\b)`, bundle
  hashes) become direct checks. `localeCompare` (`countsByFolder`) becomes a fixed comparator: by count, then bytewise
  [m4].
- **Atomic writes** keep their steps: open the parent directory as an `os.Root`, stage with `O_EXCL` inside it, fsync,
  rename or link inside it, re-check descriptors by file identity. They preserve BOM, line endings, final newline, mode
  and ownership, and refuse hardlinked targets. Every OS-specific part is in `internal/platform`; nothing reads `/proc`.
- **ripgrep and git** get the same arguments (`--json`, `core.fsmonitor=false`, no link following).
- **Concurrency:** per-path locks become a keyed lock map with ordered acquisition. A cancelled call stops waiting.

## 5. nibash

### 5.1 The tool

```
nibash
  command      string, required
  description  string, optional: what the command is for, in 5 to 12 words, none for a one-liner
  timeout      number, ms; default 120000 (600000 for a call that only waits), at most 600000
  background   boolean; run detached, return a job id and log path at once
```

`description` is optional, as in Claude Code's Bash, so it costs nothing when unused [m6]. It is kept with the call and
handed to the renderer as the stated purpose, the input a later decision model would use (section 11).

`expect` is optional too: what the agent expects or wants to learn ("all pass; if not, which and why"). The decision
model's question then asks above all for a line that shows the expectation did not hold, and the summary prompt asks to
lead with what contradicts it, a run that meets it getting one sentence. On the 33 recorded captures
(`NIB_CAPTURES_EXPECT=1`), with an expectation written per case: the decision model alone kept every needed line in 27
cases against 25; the summary arm kept 27 either way (pytest-v-fail gained, go-build-x lost) with summaries a quarter
shorter (6,381 characters against 8,394) and 5% fewer bytes shown, apart from javac-errors, a list, which the decision
model then judged to need every line and cut instead of summarizing.

The `skim` tool reads files through the same shaping as a long output, its `expect` the purpose, and a repeated whole
skim shows only what the file gained (`docs/design-decider.md`, section 18).

The tool description says plainly:
- this is nibash, a bash interpreter (mvdan/sh, bash dialect);
- `cat`, `head`, `tail`, `grep`, `egrep`, `fgrep`, `rg`, `sed`, `cut` and `wc` are nib's own when their output goes
  to the model or into another of them, and then print anchored rows (the list comes from `ownCommands`, which the
  server instructions name too);
- `git` is nib's own for the forms it reshapes (status, `add -v`, `rm`, `ls-files`, diffs and stats of `diff`, `show`
  and `log`, and `show` and `log` in git's default format) when its output goes to the model: it runs the real git and
  prints each folder of a path list once, a stat row's bar as the exact counts it draws, a diff's lines as rows of the
  files as they are now, and each commit header as one line (short hash, the author's email unless it is the user's own,
  local date to the minute), the one place besides `ls -l` and `ps` its output differs in content;
- `find` and `ls` are nib's own the same way for the forms that print one path a line: the real program runs, and each
  folder of its paths prints once; for `ls -l`, so does what most rows of its columns share (section 5.4, "ls -l");
- `ps` is nib's own the same way for the forms that end in a command line, which prints short (section 5.4, "ps");
- every other command, and those names in any other position or written as a path (`/usr/bin/grep`), is the real
  program;
- `type cat` and `command -v cat` name the system program, since that is what runs elsewhere [missing].

The 2048-character test covers this description too.

### 5.2 Sessions and state

- **A fresh interpreter per call:** each call gets a new `interp.Runner` in the project directory (a worktree
  subagent's: its worktree, section 13); no directory, variable or function carries over (section 13, "Stateless
  calls"). Claude Code's Bash keeps only the working directory [M6], and its system prompt tells models to avoid `cd`
  anyway. What an agent keeps across calls is its jobs (section 5.7) and its named directories, which live in the
  server. Claude Code subagents share their parent's MCP connection; each one nib's hook names has its own jobs, and so
  does each OpenCode session (section 13).
- **Calls run in parallel.** No call waits for another; a command past its timeout goes on as a job instead of holding
  anything.
- **Ending.** SIGTERM, SIGINT and, unless nib's parent had it ignored, SIGHUP end nib as its client's going does: each
  call that runs is cancelled (the MCP SDK would wait for it), with `server.ErrEnding` as its context's cause, its
  programs are ended, then the sessions' jobs. After a signal, a call deaf to that holds nib for 6 seconds at most.
- **Each call:**
  - re-applies stdin `/dev/null` and the terminal sink as stdout and stderr, so an `exec >file` from an earlier call
    cannot capture later ones [m3];
  - sets `GIT_TERMINAL_PROMPT=0`, `GIT_PAGER=cat`, `PAGER=cat`, `TERM=dumb` and `GIT_ADVICE=0` for children [m3].
- **Shell options:** bash dialect, no `pipefail`, no `errexit`.
- **Quirk:** mvdan runs a pipeline's last stage in the parent shell (`runner.go:506-521`), so `... | read v` and
  `... | cd x` change the rest of the call, unlike bash. The description notes it [M9].

### 5.3 Stage classification and records [B1, M1, M3]

Before running, nibash parses the command with mvdan's parser and marks each simple command (`CallExpr`, keyed by its
position) as **nib** or **real**.

**A command is nib when all of the following hold:**
- Its name is a literal nib command name.
- No function of that name is defined in the command.
- Every word whose options matter is literal. A word with an expansion (`$f`, `"$@"`) counts as an operand, as it does
  to the tool unless it expands to an option: then the system program runs, also where the command is joined to other nib
  commands by links (Standing in, below). Where the command line only fails because of an
  expansion (sed's script in `sed -n "${r}p"`, cut's list), the decision waits for the command to run: it is nib's own if
  the expanded words allow, else the system program runs with the usual note. Such a command never joins a link.
- Its standard output goes to the terminal sink (no redirect, and the pipeline's last stage), into a pipe whose next
  stage is itself nib, or, from inside a compound command (a loop, block, `if` or subshell) that is a pipeline's stage
  before a nib command, into that pipe. A stage inside `$(...)`, with an output redirect, or before a real program is
  real.

Everything else is real. nib commands only ever write to the model or to another nib command, so what they print never
reaches a file or a program; what passes between them is exact all the same, as `wc -c` and `grep $'\r'` tell.

A command that meets every condition but the options (an option, count, script or pattern nib's own does not implement,
written literally or reached through an expansion) runs the system program; when its output reaches the model and it
printed anything, the call ends with one note per such command,
`[grep ran as the system program: ..., so its lines are plain output, not edit anchors]`, saying whether an option or
form, or a pattern RE2 cannot run exactly, was the reason. A command written as a path is not noted, as its caller chose
the system program, nor is one whose lines nib's own would have printed plain as well: `wc`, a row command none of
whose arguments names an existing file or directory, which reads only standard input, and the commands nib's own only
reshapes (`git`, `find`, `ls`), whose plain output tells the model nothing it would act on.

**Links:** where two nib stages are joined by a pipe, the writer sends **records** to the reader over a bounded Go
channel and writes no bytes. The interpreter tells nibash of each pipeline's pipe as it makes it (`interp.PipeStart`),
and the link is kept under the `(dev, ino)` of both its ends: Linux gives the two one, macOS and the BSDs each its own.
- A record is a line of text plus, optionally, its origin: the canonical path, the 1-based line number, the snapshot
  version it was read from, and whether it is a grep match. A record's text is the file line itself, never a prefixed
  form like `12:text`. Whether the user asked for `-n` changes only how the line would print, and the terminal prints
  anchored rows anyway.
- **The channel is bounded** (1,024 records), so the writer waits for the reader.
- **When the reader ends,** it closes a done signal. The writer then stops sending, keeps reading its own source to
  count for facts if asked (section 5.6), and ends.
- **A stage that never starts,** as one whose redirect fails, ends its side of the link all the same: the interpreter
  tells nibash of each end of a pipeline's pipe before it closes it (`interp.PipeEnd`), and an end no command took is
  ended there, or the stage at the other end would wait for ever.
- **Cleanup:** the link is removed from the call's registry when both ends of its pipe closed. The registry dies with the
  call, so a reused `(dev, ino)` from another call cannot meet stale entries, and a new pipe's link replaces what one
  before it in the call left under the same.
- **Exact bytes** (`lines.go`): a record's `text` is what nib shows, `raw` the line's bytes where they differ (a carriage
  return at the end, a byte order mark, invalid UTF-8), and `open` marks a last line without its line break, which the
  next record a reader gets goes on with. Commands match, count and pass on the bytes; rows show the text.
- **Input from a real program:** a nib reader whose input comes from one, or a file redirect, reads bytes and makes plain
  records without origin. `<(...)`, named pipes, `/dev/null` and the shell's descriptors by their `/dev/fd` paths are
  streams the engine opens for one reading (`OpenStream`).
- **Standing in:** where a command joined by links turns out as it runs to need the system program, that program runs in
  its place: its input is a pipe filled with the records' bytes, and the lines it prints become plain records.
- **Origin:** a nib command reading a file holds it as a snapshot through the engine (8 MiB text limit). A file it
  cannot hold (too big, binary, still changing) gives plain records.

**Rows in band:** where the writer side of a nib reader's pipe is a compound command, or a command decided as it runs,
several commands may write to the pipe: `echo`, real programs and nib commands alike. So may a nib writer's own standard
error, sent into the pipe by `2>&1` or `|&`, which a link would lose. A link cannot keep their order, so the reader
reads the pipe's bytes, and each nib writer there puts each record in the call's registry and writes one line naming it,
`ESC nib-row:TOKEN:ID`, with a random token per call; the reader turns such a line back into the record and every other
line into a plain record. No program can name a row, since only the call knows the token. The classifier marks such
writers with `+` after their reader mode and such readers with the mode `W`.

**Buffered like a program:** a nib command writing to a real pipe or a file holds up to 64 KiB (`pipeCapacity`) and
writes it when it ends, before each write to its standard error (so `2>&1` keeps their order) and before each read of
its own input (so a pipeline still streams), as a program's buffered output and a pipe's capacity do. Written row by
row, a small output met a reader that stopped early (`| head -3`) halfway, and its writer's real exit status was taken
for SIGPIPE, which the program writing the same lines in one go never meets.

**git for the model through head and tail:** a git command whose output goes on through nothing but nib's own `head`
and `tail` selecting whole lines by count, or `cat` without `-n`, each reading the one before it by a link, to the model
(the pipeline's last stage writing to the terminal, or into a loop's or block's pipe that such stages read), gets `>`
at the end of its marker. It then streams the records it would give the terminal, one for each line git prints, whose
text stays git's line: `head` and `tail` count and keep them as they would the system git's lines, and only the
terminal reshapes them. Each record of a commit header or of a file's part of a diff names its part, and the terminal
reshapes a part's lines only as far as it holds them: a commit header's one line only when all of its lines came, its
message without git's indent only then, and a diff's own header lines (`diff --git`, `index`, `---`, `+++`) left out
only when a line under the file's header came. Without `>`, into anything else, git sends its own lines as records
with nothing but path marks, also into a loop's pipe in band, so a nib `grep` there reads git's `+` and `-`.

**Filters keep origin:** `cat`, `head`, `tail`, `grep` (without `-c`, `-l`, `-o`), `rg` (likewise) and `sed` scripts
that only select lines; `cut -c` keeps it for a line it leaves whole, and for a file's line it shortens keeps the
stretches it kept. **Aggregates make plain values:** `wc`, `grep -c`, `grep -l`.

**Rows piped into a real program:** a command that would be nib's own and print rows, writing into a real program
whose output reaches the model, is real, so the model gets plain text. The classifier lists such pairs where the rows
are a file's, read by that command or by a nib command before it in the pipeline: a listing or a program's lines had no
numbers to lose. The first call of an agent with one ends with a note naming the command and the program and pointing
at `read`'s `path:A-B,C-D` and `maxLineLength`; the store's lesson key `rows-piped` keeps it to once per agent.

### 5.4 nib commands [m7]

Chosen by measured use and anchor value; the fallback log (`nib stats fallbacks`) says which forms agents miss:

| Command | Options handled as nib |
| --- | --- |
| `cat` | `-n -b -s -v -E -T -A -e -t -u` |
| `head`, `tail` | `-n` and `-c` with `N`, `-N` (head: all but the last N), `+N` (tail) and suffixes to MiB, `-N`, `tail +N`, `-q`, `-v`; `tail -f` and its kind are the system's |
| `grep`, `egrep`, `fgrep` | `-n -r -R -E -F -G -P -v -i -w -x -l -L -c -h -H -s -q -o -a -I -m -A -B -C -NUM -e -f --include --exclude --exclude-dir --binary-files --line-buffered`; `-z` with `-q`, `-l`, `-L` or `-c` over files, on Linux and Windows, where `grep` is GNU's |
| `rg` | nearly every option, `--files` as a listing; `-r`, `--json` and colors are the system's |
| `sed` | `s` (flags `g p i I` and a number), `y d p q Q = a i c`, blocks, `!`, every address but `addr,~N`; `-n -E -r -e -u`, and `-i` with `-s`; `-i.bak`, `N`, `h`, `w`, labels and comments are the system's |
| `cut` | `-c`, `-b`, `-f` with `-d` (one ASCII character), `-s`, `--output-delimiter`, `--complement` |
| `wc` | `-l -w -c -m` |

Any other option makes the command real.

**cut -c counts as the system cut does.** GNU cut counted bytes for `-c` until coreutils 9 learned characters in a
UTF-8 locale, and distributions patch it differently, so nib asks: before a `cut -c` runs as nib's own, the `cut` on the
command's `PATH` (in bwrap under the sandbox) cuts characters 2-6 of a probe line holding a two-byte character, an
invalid byte, a truncated sequence and a four-byte character, in the command's environment, and the answer, bytes or
characters with each invalid byte as one, is kept per program and `LC_ALL`/`LC_CTYPE`/`LANG`. Any other answer runs the
system `cut`. A file's line it keeps whole stays its record; one it shortens keeps its origin with the stretches kept,
as UTF-16 offsets, when the line is the file's own text without color codes and every stretch falls between
characters, and prints as `[line N, chars A-B, C-D of L]|TEXT ... TEXT`, never an anchor. Otherwise the selected
bytes go on as plain text: a split character, a line with color codes, the first line of a BOM file (the program reads
the mark the view leaves out), a streamed file and grep's prefixed lines. `cut -f`'s fields always print as plain text.

**sed** (`sed.go`) reads its script into commands and runs them on each line's bytes, holding a line back only where an
address asks whether it is the last. A script that only selects lines emits the file's records; one that changes text
emits plain ones. What it cannot do exactly as GNU sed (a group that may hold one of several alternatives, which POSIX's
rules pick and RE2 does not, the empty pattern, an unknown escape) refuses in `prepare`, and the system sed runs.

**sed -i** (`sedinplace.go`) prints nothing, so it is caught in the exec handler, as the deleting commands are, wherever
its output goes. Each file is its own input, with line numbers, `$` and ranges of its own, as GNU's `-s` has it, and a
`q` ends the command with the files after it untouched. `Engine.Rewrite` replaces the file under nib's lock on it, a new
file under the name with the old owner, mode and access list, which is what GNU does too. A wrong edit is worse than a
wrong print, so there is more it leaves alone: a file that is a link, has other names, is no UTF-8 text or is over the
text limit, and, for text past ASCII, a script with letter classes or ranges, `\b`, `I`, a change of case or a pattern
that can match nothing, on which RE2 and the C library may differ (`exactOn`). The files are independent, so the system sed takes
over from the first such file on. `TestSedEditsFilesAsTheSystemSedDoes` compares random scripts over random texts with
the system sed to the byte; `NIB_SED_ROUNDS` runs more of them. The call lists the files either sed changed, at most ten
of those the agent saw no line of, and counts the rest.

**Searching:**
- `rg` runs `rg --json`. `grep -r` has `rg` list the files that may match, with GNU's selection (`--no-ignore --hidden`,
  braces in a glob taken literally, with a note), and searches each as a named file; a pattern Rust's syntax refuses
  lists every file. Paths that cannot be read are named and fail the command, as GNU's.
- A pattern is translated to RE2 (`regex.go`), matched leftmost and longest as POSIX has it, with Unicode classes. A
  feature that cannot be translated exactly makes the command real: backreferences, `\<` and `\>` away from a word
  character, a repeat of a repeat, and a range across kinds of character such as `[ -~]`, which most locales order as a
  dictionary does (in `en_US.UTF-8` it holds no letter). `[a-z]`, `[A-F]` and `[0-9]` are the same everywhere on ASCII;
  on other text most locales count `é` into `[a-z]`, which nib's `grep` and printing `sed` do not. `-P` goes to RE2 as it is, leftmost first as Perl matches, unless it holds what the
  two read otherwise (`\w`, `\b`, `\s`, POSIX classes, lookaround).
- A file with a NUL byte near its start, or a matching line that is no UTF-8, is binary as to GNU grep: only
  `grep: FILE: binary file matches` is said of it, on standard error.
- Without `rg` on PATH, recursive search is real, with a note [missing].

**Paths:**
- Relative paths resolve against the shell's current directory (`hc.Dir`).
- Paths print through the engine's display rule (named directory, else relative to the server directory) [M9].
- Files are read through the engine: sandbox, roots, named directories and the snapshot store. A line a nib command
  showed whole counts as displayed for `edit`, exactly as after `read`.

**ls -l** (`lslong.go`): of the `ls -l` rows agents read, two thirds of the characters stood before the name, and nearly
all of them were the same on every row: the mode, the owner twice, the day. So the terminal says once, in a header above
a run of rows, what more than one of them has and most have (the modes of files and of folders, `owner:group`, the
day), and names the columns that are left; a row prints its size, time and name, and before them what differs.
- **A row is read strictly**: the ten characters of the mode, the count, as many names as the options leave (`-g`, `-o`,
  `-G`), the size, a date in the styles of the C locale, others like it, `long-iso` or `full-iso`, and a name that is
  there, in the shell's directory, in one the command line names or under the last `FOLDER:` heading. Any other line
  (`-i`, `-s`, `--time-style=+FORMAT`, `--author`) prints as `ls` wrote it.
- **Left out**: the padding, a link count of 1, a folder's count, which on many file systems is always 1, and the mode
  `lrwxrwxrwx`, which every symlink on Linux has. A folder's name ends in `/`, so a row tells its type without a mode; a
  socket, device or pipe always shows its mode. `total`, `.` and `..` stay: `.` holds the folder's own mode, and all of
  them and the folders' sizes would save 4% more.
- **A header prints again** only where one of its own makes the run shorter than going by the one above it, or where more
  than `headerReach` (3) rows stand between. A run that would not lose `listingSaves` (16) characters stays as it is.
- It is a form of the terminal's, laid out after the cut and the folds, as the folders of paths are: a record's text is
  `ls`'s line, so `cut -c1-150`, `head` and `grep` between `ls` and the terminal keep it, and programs, files and the log
  get `ls`'s own lines. A row numbered with its log line stays whole.

**ps** (`ps.go`, `process.go`): agents mostly read `ps -eo ...,args` through `cut -c1-N`, and of 208 rows of Java
processes they read in a month, 172 ended before the class, in options every such process has. So the terminal prints
what tells which program a process is, and leaves out the rest.
- **A line is read strictly**: the columns are those `-o` asks for, or the ones the header of `ps aux`, `ps -ef` and the
  like names, each with a known number of words, and the last must be `args`, `cmd` or `command`. Any other form (`comm`,
  a renamed column, `--forest`, `-H`, `-O`) prints as `ps` wrote it, and so does a line that does not fit its columns.
- **Left out**: the padding, `/usr/bin/` and the like before a program, and between `java` and its class, `-jar` or `-m`
  all options, as one `…`, with the folder of the `java`. The user's home folder prints as `~/` where a word starts with
  it. An option's value may hold spaces, which `ps` does not tell from the ones between words, so on Linux nib takes the
  words from `/proc/PID/cmdline` when they are the ones `ps` printed.
- **Added**: `(in FOLDER)` on rows that show the same command for processes working in different folders, from
  `/proc/PID/cwd`; only rows that reach the terminal count. The sandbox lets a program see the machine's processes but
  not where they work, so there nib does not tell it either.
- **Secrets** print as `[redacted]`, by the forms the ledger's texts are cleaned with (`decider.Redact`). The log, and a
  program that reads `ps`, get them as they are; a model that judges or summarizes the output reads the lines as they
  print (`sink.reworded`).
- **Between nib's own commands** a record's text stays `ps`'s line, so `grep`, `rg` and `head` see what they would under
  bash. A `cut` to a width (`-c1-N`) passes on the cut line, as bash's would, and the width, which the short line then
  fills; `(in FOLDER)` stays inside it, losing its first parts before the command loses its end. When a `grep` matched
  only options left out, the first match prints between the marks (`java … -Dapp=shop … org.example.Main`). A line
  changed any other way (`grep -n`, `cut -c5-`) prints as it is.

**busy** (`busy.go`, `platform/processes_linux.go`): the answer to "what uses the machine", which agents otherwise put
together from `uptime`, `free` and `ps --sort`. It reads every process's processor time twice, `busySample` (0.5 s) apart,
so a row tells what is used now, where `ps` gives the average over a process's life, and its memory without files' pages
and what it shares, so the sums of a folder count nothing twice.
- **By folder**, since that is what tells one session's work from another's: a process counts for the repository its
  working folder is in, else for that folder. One that uses less than a twelfth (`busyParts`) of all that is used counts
  for the folder above it, and so on up to `/`, which prints as `elsewhere` with the processes whose folder is another
  user's to see. A folder below which another has a row prints as `rest of FOLDER`.
- **It is a command and no tool**: a tool's definition is in every session's context, which costs more than all `ps`
  output agents read. The tool description names it; the first `busy` of an agent says that `busy DIR` lists processes.
- Like `git-each` it has no system program, runs wherever its output goes, and gives way to a program of its name on
  `PATH`. Only Linux tells nib what it needs, so elsewhere there is no such command, and in the sandbox, which hides
  where processes work, it is refused.

**git-each:** a nib command without a system program of the name, as `busy` is, for workspaces that hold many repositories,
where agents otherwise write the same `for r in ...; do git -C $r ...; done` loop again and again. It is an own command
(`renders`) like `git`, classified the same way, so where its output reaches the model each repository's git is nib's
`gitPlan` with `-C` and git's output is shaped as git's own is. The repositories are `engine.Repositories`, the walk
searches already make for nested repositories, here with the untracked ones too; a directory in a folder its repository
does not track, where git lists nothing below, is walked as one outside git, so the worktrees of a workspace's ignored
lane are found, and a walk that finds none says so and fails. Each header is a pending record of the output: it goes out
before the first record or standard error of that repository's git, and not at all when git printed nothing. The output
folds: its first record is held while it is plain text (no path git named, no reshaped or anchored row), and when no
other follows, it goes out alone on the header's line as `NAME: TEXT`, so a one-line answer per repository (`git-each
status -sb`, `git-each log -1 --format=%s`) reads as a table. Where the output reaches neither the model nor a nib
command (a file, a real program, `$(...)`) the classifier leaves it a program, and the exec handler runs the same plan
writing git's lines and the headers as text. `{base}` reads `"base"` from the repository's `nib.json`
(`names.BaseBranch`, beside `ConfigFile`), else the upstream of the checked-out branch when it tracks a branch of
another name (a lane cut from `java-rewrite` tracks `origin/java-rewrite`, and `origin/HEAD` would list that branch's
whole history), else `git symbolic-ref refs/remotes/origin/HEAD`. An upstream that is gone or of the branch's own name
is passed over. `git rm` and `git clean` are refused, since the trash only takes what they delete through `gitTrash`,
which writes straight to the call's output and runs one repository. The command rules see `git-each ARGS` as `git ARGS`
too, and add every repository it runs in to the directories whose rules count.

**`git worktree add`** (`worktree.go`, `internal/engine/worktree.go`) shares the new files' data with the worktree it runs
in. git has no such way: it writes every file out of its objects again, 271 MB for one project that had 43 worktrees. The
steps are git's own with one between them: `git worktree add --no-checkout`, nib's clones (`FICLONE`), and the
`git reset --hard --no-recurse-submodules` with which git fills a worktree too, so what it prints is the same.

- **What makes it right** is git, not nib. nib clones a file only where both indexes hold the same content for it and the
  source's is not changed on disk, but then git's `update-index --refresh` reads every clone and compares its content.
  One that differs, as when it changed in between, is a changed file to the reset, which writes it anew. That is also why
  files with converting attributes are left out: git would take a clone for right whose bytes a checkout writes otherwise.
- **What it costs** is time. git reads each clone from the disk, as a clone shares no memory with its source, where to
  write a file it waits for nothing. nib has the kernel read the clones ahead as it makes them, which took reading 3,700
  of them back from 0.7 s to 0.05, and starts what git can do at once together. What is left is some 0.3 ms a file, more
  on a busy disk, so nib leaves files of at most 4 KB, and repositories whose others hold under 1 MB, to git: over the 54
  repositories of one workspace that clones 45% of the files and shares 80% of what they take. A worktree of each of
  those, on a machine under load, took 15 to 19 s for git's 8 and wrote 120 MB for 340. One repository of 882 files and
  265 MB took as long as with git and wrote 1 MB for 271.
- **What was tried and left out:** `git reset` without `--hard` for writing and checking the index in one go, as it adds a
  line to the log of `HEAD`; and writing the files' times into the index without reading them, as then nothing would
  notice a file that changed under nib's hands.
- **Where git does it alone:** wherever settings, hooks, the shell's variables, its umask or words nib does not know could
  make the result another one. A hook would run, but through `git hook run`, which gives it other variables.
- **`nib worktree add ARGS`** (`cmd/nib/worktree.go`) is the same for programs that run git themselves, as zenit-dev
  does for its lanes: git's words, output and exit status. An older nib answers `Unknown command or option worktree` with
  exit 2, by which such a program knows to run git.
- A worktree whose reset fails, as on a full disk, or whose call is cancelled is taken back, as git takes back its own.

### 5.5 Real programs and interp builtins

- **Real programs** run under nibash's exec handler:
  - `platform.Prepare` gives each command its own process group (on Windows a job object it joins suspended, before it
    runs);
  - on the client's cancellation of a call that still waits, or the connection's end, the group gets SIGTERM, then
    SIGKILL after 3 s; `kill` sends its own signal and nothing more (section 5.7);
  - `WaitDelay` bounds the wait for output a daemonised child keeps open [missing].
- **Output to the model:** when `hc.Stdout` or `hc.Stderr` is the terminal sink, the program writes into a pipe that the
  handler drains into the sink before returning. Output therefore keeps its order relative to the commands before and
  after. When both are the sink they share one pipe, so `2>&1` interleaving is real.
- **`kill`, `jobs` and `wait`** are interp builtins that mvdan does not support for real processes (`builtin.go:1026`).
  nibash's `CallHandler` renames them to its own commands, also after `builtin` or `command`, which act on real process
  groups and on the job table (section 5.7) [B2].
- **`printf`** is bash 5.3's, formatted by nibash (`printf.go`) and printed through mvdan's `%s`, since mvdan's own lacks
  most of bash's forms. It covers the escapes of a format and of `%b` (`\c` ends all output there), `%s`, `%b`, `%q`,
  `%Q`, `%c`, the integer conversions with every flag, `*` widths and precisions, bash's numbers (`'a`, octal, hex,
  white space before, a missing operand as 0), and `%e`, `%f` and `%g` as glibc formats a long double: the operand is
  read exactly (`big.Rat`), rounded to a 64-bit mantissa and printed exactly, half to even, on linux/amd64, the one
  platform checked against bash. What depends on the locale or the machine goes to real bash's `printf`: float input
  outside the C numeric locale (bash reads `2.25` as invalid under `nl_BE`), text past ASCII under a width, precision
  or `%q`, `\u` past ASCII outside UTF-8, floats on other platforms, and also every error bash reports, `%a`,
  `%(...)T`, the `'` flag and glibc's `%#g` after a carry (`1.e+06`). `printf -v NAME` assigns through `eval` in the
  caller's scope. `printf_test.go` compares 1,700 written forms in three locales and 66,000 seeded random numbers with
  bash byte for byte, and pins which forms nibash formats itself.
- **`PIPESTATUS`** is the interpreter's own since the fork (section 5.10): each pipeline and each simple command sets it.
- **`time`** is nibash's (`timing.go`, through `interp.TimeHandler`): it adds up the user and system time of the programs
  that ended under it, prints to standard error and follows `TIMEFORMAT` and `-p`. nib's own commands run inside nib, so
  their processor time goes uncounted, and a note names them.
- **`umask` and `ulimit`** hold for the programs a shell starts: Go cannot give a child another mask or limits, so such a
  program starts through real bash, which sets them and becomes it (`programSetup`).
- **What bash has and nibash lacks** (`unrun.go`): `coproc` and `DEBUG` and `RETURN` traps written in the command line
  refuse the whole call before anything ran, naming the construct. `history`, `fc`, `complete` and `bind`, which answer
  nothing in a bash that runs a command line, do so here; `compgen` runs in real bash.
- **Deleting commands** (`rm`, `unlink`, `git rm`, `git clean`, `find -delete`, and `rm` run by `xargs` or by a `find`
  that ends in `-exec rm`) and nibash's `trash list` / `trash restore` are caught in the exec handler before
  classification matters, wherever their output goes, so what they delete goes to the user's trash (`internal/trash`,
  shared with `edit`'s `REM`; the record of what this server trashed is the session's, main agent and subagents). `rm`
  and `unlink` are reimplemented with coreutils' messages, quoting (`quoteaf`'s shell escapes), prompts and exit status,
  and refuse what they lack rather than run the system program; `git rm` and `git clean` learn what they would delete
  from a dry run of the same words, and `find -delete` from a run with each `-delete` replaced by a marked `-printf` and
  `-depth` set, again while it finds folders its deletes left empty (`-empty`). A `find` that is not GNU's, as macOS's,
  has no `-printf`: there `-exec printf` prints the marked paths, `-prune` with `-delete` deletes rather than being
  refused, and a folder that still holds something stays without a word, as that `find` does; a file that could not go
  to the trash still makes the exit status 1, where that `find` gives 0. `xargs` and `find -exec` run with a marked
  `printf` in `rm`'s place, whose words nibash's `rm` then gets (`trashthrough.go`). This is one deliberate
  difference in effect from bash: a deleted file can be restored. A system `rm` nibash sees but cannot replace, in a
  `bash -c` script or behind `sudo`, deletes, and a closing note says so.
  - **Disposable folders** (`disposable.go`). The trash kept what builds write again and again: on 2026-12-25 a disk of
    3.7 TB was 98% full and one project's build folder had put 98 entries in it. `nib.json`'s `disposable` names folders
    whose deletes are final. That is the one list by which nib gives up the way back, so it takes more than the list. git
    must ignore the folder and track nothing in it, since `build` names source packages too; outside a repository the
    list alone decides. And what goes must neither lie in a repository below the folder nor hold one: that same build
    folder held 42 worktrees with work in them. What fails goes to the trash with the reason, told once for each folder.
    A link is never a disposable folder, and a path through one counts where it leads. git is asked once a call for each
    folder, as `find -delete` may name thousands of files in it; a folder to delete is walked for a `.git` first.
- **A failed directory change ends the call.** Before a call runs, in the foreground or as a job, each `cd`, `pushd`
  and `popd` whose failure the command line leaves unhandled (by `set -e`'s rules: outside `if` and `while` conditions,
  before `&&` or `||`, after `!` and a pipeline's earlier stages, not in the background) becomes `cd ... || stop $?`,
  function bodies and `$(...)` counting as unhandled of their own. `stop` marks the call halted and exits the
  interpreter it runs in; from then on the `CallHandler` turns every command the halt reaches into `exit N` and the open
  handler refuses a redirect's file. A fatal handler error is not enough: mvdan drops one at a subshell's end and prints
  one leaving `$(...)` as an expansion error, then goes on. The call or the job's log ends with
  `[cd DIR failed, so nothing after it ran]` and the change's status. The shell's `EXIT` trap still runs, as bash's
  does when `set -e` ends it (section 5.7, Traps). A kill of the shell halts a call the same way (section 5.7). This is
  another deliberate difference in effect, beside deletion, `nib.json`'s refusals, the kills nibash refuses and the
  end of a call over its memory.
- **A call's memory.** The programs of a call, and of the jobs it starts with `&`, share a budget (`budget.go`), which
  the kernel holds (`platform.Budget`). On 2026-12-23 one script that read 1.5 GB of files into memory stopped a machine
  of 48 GB for 14 minutes and cost a build and three runs of another session: nothing limited what a call may take, and
  the kernel ends a program only once swap is full too.
  - **Where the limit lives:** a control group per call, made for its first program. Only a group handed to nib may hold
    groups of nib's making, so as it starts nib asks the user's systemd (`busctl`, no D-Bus library) for a scope with
    `Delegate`, holding nib itself. nib then moves to the leaf `nib` below it, since a group that holds processes hands
    no limit on. Moving once, instead of keeping a process to hold a scope for the calls, lets a program start straight
    in its call's group (`CLONE_INTO_CGROUP`) also where nib was started in an ssh session, whose group no process of the
    user's may leave by itself. It took 0.2 s on a loaded machine, a call's group 0.6 ms.
  - **What it says:** `memory.max`, no swap, and `memory.oom.group`, so all of the call's programs go at once.
  - **What the call does:** a program ended by SIGKILL looks at what its group met since it started. `oom` counts the
    group's own limit, `oom_kill` also a machine out of memory, which the note tells apart. Either halts the call as a
    failed `cd` does, but handled or not: `gen > file; mv file target` must not go on with half a file. The call's jobs
    halt with it and it with them, since `big & wait; echo done` would else say done of a job that is gone.
  - **Who goes first:** each of these programs is marked (`oom_score_adj` 1000) as the first to end when the whole
    machine runs out. All else in a session, the client included, has one and the same mark, so the kernel would choose
    by size. Go cannot mark a child before it runs, and on a busy machine a program has started others before nib gets
    its turn, so nib looks through the call's group until it finds nothing without the mark.
  - **Who is left out:** nib's own searches, and the programs `unlimited` names in the nearest `nib.json` that has it, as
    a build tool that admits work by the memory left, and whose daemon would else live in the group of the call that
    happened to start it.
  - **Where there is none** (another OS, no systemd, a container that refuses the start) the tool offers no `memory` and
    its description promises no limit. While systemd has not answered, the limit counts as there: a call that runs before
    it is, or after systemd refused all the same, says so. nib asks only a systemd that is process 1 where nib runs,
    since a container that reaches the host's would have it move the stranger who has nib's number there.
- **An overloaded machine** (`overload.go`). Agents work beside each other and none sees what the others start, only that
  its own calls take longer, so one is told when the machine does so much that hardly anything gets done.
  - **When:** the load of the last minute is 6 times the processors (`overloadLoad`), and programs waited for a
    processor, the disk or memory in half of the last ten seconds, since the load goes on for a minute or two after its
    cause. Of 253 moments in which agents had run `busy` on these machines, 63 had a load of 2 to 3 times the
    processors, 15 of 3 to 4 and 5 of 4.0 to 4.3, all at work; one had 9.4 times, with programs waiting for the disk 74%
    of the time and for memory 62%. Pressure alone does not tell: a few builds already have some program waiting for a
    processor all the time, and a program at its call's memory limit waits for memory on a machine that is otherwise
    idle.
  - **What it says:** the load and the folder that uses the most, measured as `busy` does, which takes half a second, but
    only then; calls that end within 30 seconds share it. An agent hears it once in 5 minutes, one in the sandbox never.
  - **A running call** looks every 15 seconds (`overloadLooks`), as an agent that hears of it only after a test run of 10
    minutes could do nothing about it for as long. It then returns as at its timeout: the output so far, the word, and
    the run going on as a job, or, for a call that only waits, the jobs still running. A client may hand an agent the
    answers of calls it sent together only once all are there, so each call that began before the agent was told returns.
    After that the agent's calls run to their ends for half an hour (`overloadBreaks`), or waiting for the job, which is
    what it should do then, would be broken off time and again.
  - **On macOS** (`machine_darwin.go`) the system tells other things, so an overload shows otherwise. All of this was
    measured on 2026-12-28 on a Mac with 8 cores and 24 GB:
    - **The load** counts the threads that run or could (`sched_nrun` in XNU) and none that wait for the disk or for
      swapped memory. For the processors it means what Linux's does: nib's Go tests made it 0.6 times the cores, a full
      `go build -a` 2 times. With programs that only spin, a job of 0.14 s took as long as ever at 3 times the cores, 8
      times as long at 5, 11 times at 7 and 18 times at 9. So the 6 holds: real work crawls there, though `git status`
      still took only 35 ms.
    - **Whether it is over:** macOS counts no waits, but the kernel also keeps the load of the last 5 seconds
      (`Machine.LoadNow`), which must be 6 times the processors too. After that build it was back at 3 while the minute's
      still fell. Only mach tells it (`host_statistics`), which nib calls through libSystem as `x/sys/unix` makes its
      calls, without cgo.
    - **Memory** that ran out does not show in the load, so there the system's own word counts whatever the load is:
      `kern.memorystatus_vm_pressure_level` at 4, critical (`Machine.MemoryOut`). By XNU's source macOS swaps once less
      than 40% of the memory programs can use is not compressed, and calls it critical below 34%, so when swapping no
      longer keeps up. The level below, a warning, does not count: Apple's `memory_pressure` held it there for a minute,
      30 GB going to swap, and commands took no longer than before.
    - **Open:** critical was not reached in that minute, so how a Mac works then was not seen. Nor was one whose programs
      keep using more memory than it has, which may crawl while the level says only a warning; that brings no word now.
    - The word names no folder, as nib does not list the processes there (`platform.SeesProcesses`).
  - **Elsewhere** nothing is told: the check is on where `platform.ReadMachine` answers.
- **What a session writes to disk** (`writes.go`). On 2026-12-25 one session was found to have written 790 GB to an SSD in
  two days: most of its tests unpack a package and leave 0.8 to 2.2 GB each, and it ran them again and again. Nobody
  saw it, the agent included, as nothing in a call's output tells.
  - **Where the count comes from:** the kernel gives the parent of an ended program what it wrote, its waited-for
    children included (`ru_oublock`, `platform.Written`), so counting costs nothing and needs no polling. It is what the
    program sent to a disk's filesystem: files in memory are not in it, nor are swap and what the filesystem writes
    besides, so the disk itself writes more (in one minute on that machine, on btrfs, 932 MB where the programs that
    lived through it wrote 320). Linux only; elsewhere the field counts writes, not bytes.
  - **What it misses:** a program still running counts only once it ends, and a daemon a program leaves behind, as
    Gradle's, never does.
  - **What it overstates:** on btrfs whoever syncs commits what every process had waiting, and is charged for it: on a
    busy machine a bare `sync -f` counted 37 MB, and 391 MB five seconds later.
  - **Who is told:** the agent, at the end of a call, or with the end of a job, whose programs wrote 1 GB or more, since
    only it can have them write less. The user, by an alert, once the session's programs wrote `NIB_WRITES` in the last
    24 hours. The alert's id changes at each doubling and never goes back while it stands, so the mod toasts each
    doubling once; `nib doctor` lists it for every session that runs, which tells which of them it is.
- **The shell's own interpreter.** A call's or a job's runner is its shell; the interpreter runs a subshell, a `$(...)`
  and each pipeline stage but the last in a copy of it. `HandlerContext.Runner` is the one a handler runs in. It tells a
  halt that reaches only the shell (bash's signal to `$$`) from one that reaches its subshells too, a shell's traps
  from a subshell's, and the interpreter `&` forks a job from.
- **Signals the shell ignores** reach its programs ignored, as bash's inherit them: a program starts through nib's own
  binary (`__nibash-exec-ignoring`, which nibash's `init` serves in any binary that links it), which ignores them and
  execs the program with its own name; in the sandbox bwrap binds that binary. nib itself takes and drops `SIGXFSZ`
  rather than ignore it, so its programs get it at its default, as bash's under the same parent would.

### 5.6 The terminal sink and rendering

The terminal is a Go object, not a pipe. It receives:
- records from nib commands;
- bytes from shell builtins (`echo`, `printf`) and from real programs, split into plain lines.

When the command finishes or its time runs out, the sink is rendered once:
- **Anchored runs:** consecutive records with origin in one file go under `[DISPLAY#TAG]` as `N:TEXT`, with matches as
  `*N:TEXT`.
  - The check happens at render time: TEXT must equal line N of the latest version of that path in this session's store,
    and the line must fit the row limit. Otherwise the row prints as `N|TEXT` (cut or ansi rows keep the bracketed form)
    [m5].
  - Rows printed as `N:` are recorded as seen.
  - Repeated-line collapsing never runs inside anchored runs [m5].
- **Plain lines:**
  - ANSI escapes are removed, and `\r` progress overwrites are resolved to the line's final text.
  - Invalid UTF-8 is shown as U+FFFD. A NUL byte marks the output as binary, so only its size is shown [m5].
  - Plain output over 20 lines collapses exact repeats with the `compress` that `read plain` uses, where the marker is
    shorter than the lines it stands for, but never digit-masked repeats: in program output, lines that differ only in a
    number may differ in what matters (`seq 1 1000` must not become one line).
- **Budget:** output past 400 rows or 30 KiB is cut; which rows stay is the decider's choice (`docs/design-decider.md`):
  the fixed cut keeps the first 100 and last 200 rows, keywords and the OpenRouter decision model keep the first 30 and
  last 100 and choose the middle; output under file headers (a diff, grep's rows) is cut file by file, a diff by whole
  hunks, with what each file leaves out named under its header.
  - The whole output goes to a log in `$XDG_RUNTIME_DIR/nib/` (falling back to a folder of the user's own under
    `os.TempDir()`). The directory is `0700`, and a log is capped at 64 MiB [m5].
  - Output past 16 MiB or 200,000 lines is written to its log as it comes, and memory keeps only its first and last
    256 KiB (`spill.go`), so a program that prints without end cannot take the machine's memory; no decider or
    summarizer reads it.
  - The fixed cut names its one gap with the log lines it leaves out (`[nibash: ...; log lines 101-4612 left out; ...]`),
    counted in the log, not in rows, so `sed -n 101,4612p LOG` shows exactly that; a cut whose middle a decider chose
    numbers each row with its log line as `N|TEXT`, so the numbers show every gap. The closing note says how many rows
    are shown of how many log lines and who chose. 30 KiB stays under Claude Code's 50,000-character result limit [m2].
  - A plain row longer than 2,000 characters is cut in `read`'s bracketed form, numbered with its log line
    (`[line 2, chars 1-2000 of 20157]|...`), and the log is kept so it can be read whole.
  - A block of at least `foldMin` (5) plain rows, `foldFailedMin` (20) when the call exited nonzero, that one of the
    agent's last `recallCalls` (50) calls showed, row for row, prints as ``[nibash: the same 15 rows from `FIRST ROW`
    your previous call showed; log lines 40-54 in LOG]`` where that is shorter (`recall.go`). The shell keeps, per agent
    (the engine session), only hashes of the rows each call showed, a folded row as a break; calls from before the
    agent's last compaction or clear (`Store.Cleared`) never fold, and a restart forgets them. Rows cut at the line
    limit, listed paths and nib's own rows never fold, but rows of `ls -l` do, by the lines `ls` printed; the marker
    then names the first one's file.
  - The `find` tool can reuse this pipeline for an `expect`: its complete filtered inventory is saved as one full
    path per line, and its `limit` controls the selection or summary's passages rather than the files searched.
    Without `expect`, or when the models fail or require every file, the engine's folder rollup or bounded page is
    returned. Explicit `skip` pages bypass model selection. Counts, log references and pagination are generated by
    nib; a summary never determines a continuation offset.
- **Facts** [M2]:
  - `head`/`tail` on a file: `[lines 1-20 of 1,234]`; none for a `head` of a file nib does not hold, which stops reading
    before it knows how many lines there are.
  - `head -c`/`tail -c` print the system programs' bytes as lines: whole lines as rows, the one cut at the edge as a
    bracketed row naming the characters it shows (plain text where the cut splits a character or the file is not held).
    The classifier never sends rows into them: a nib command before one writes the bytes a program would.
  - `head` on a nib `grep`: the writer keeps counting after `head` stops reading, for up to 2 s, without writing, and
    the renderer adds `[20 of 312 matches shown, from 4 of 17 files]` ("at least" when cut short).
  - A real program before `head` is closed at once, as in bash, and the fact covers only what `head` received.
  - `tail` of a program's output that leaves `tailNoted` (10) lines or more out keeps all of it in a log and says what it
    left out: `[4,762 earlier lines in LOG]`; fewer get no note and no log.
    With a decision model or a summarizer, the lines it left out may first be checked by the decider and the ones the
    call needs added after the tail's own output (`docs/design-decider.md`, section 17).
- **Exit status:** a nonzero exit status ends the output with `[exit 1]`, naming the command that failed with it when
  the command line has more than one (`[exit 1: make]`): by its program alone, or as written when another command of
  the line runs a program of that name (`[exit 1: make test]`), which the closing `[nibash: ...]` line does too. Before
  classify, nibash reads each program the
  command line runs outside a condition and a pipeline (`failwatch.go`): its words, whether its standard error goes to
  `/dev/null`, what an `&&` chain skips when it fails and whether what follows handles that; after classify each gets
  `NIBASH_STEP=N` for itself, which the exec handler reads to record a failure and `environ` keeps from programs. A
  failure the exit status does not tell, whose message went nowhere or whose chain stopped unhandled, is named in a
  closing `[nibash: ...]` line. A command whose standard error is `/dev/null` writes it to a stand-in that discards it
  as `/dev/null` would but keeps the first line, which the closing line of its failure quotes (`[exit 2, its stderr
  discarded: "rg: x: No such file or directory"]`), so the agent learns why without running it again.
- **Files changed by the command** [missing]:
  - Before the call, nibash notes size and mtime of every file the session's store holds. Every file a redirect opens
    for writing is noted through `OpenHandler`.
  - Afterwards it lists those that changed or were created, with their new tags:
    `[changed by this command: ~orm/A.java#9C10 (was #3F2A, +1 -1), notes.md#1B2C (new)]`, the counts from a line diff
    against the version held before.
  - A file whose old version the agent saw some of and that changed in at most 10 lines (`changedLines`) is followed by
    the change, its header then `-|` rows for removed lines and `+N:` rows of the new version, recorded as seen, and the
    kept line before a hunk that only removes. One command shows at most 30 such rows (`changedRows`); later files, and
    every larger change, give their counts only (`Engine.Changed`).
  - Files under the temp folder (`os.TempDir`, canonical) of which the session holds no line seen or known are not named
    but counted, `2 new files in the temp folder` or `1 changed file in the temp folder`, in the same note: an agent's
    scratch output it never read tells it nothing by name. Reading one makes it a file like any other.
  - A file whose new content equals a here-document or here-string body in the command, or what an `echo` of plain
    words prints, is recorded with every line known, as after `write`, since the model typed it. Lines such a text
    added to a file the agent saw print as one `[lines N-M as you sent them]` row instead of `+N:` rows.
  - A held file something else is changing is left out unless a redirect of the command wrote it, so a log a build
    appends to is not called changed by a `sleep; tail` beside it. At the start, a held file counts as changing when it
    already differs from the newest version the session holds (read only when its modification time is later than when
    the session first held that version), when another running call or job of the session names it, or when an earlier
    call found it changing and it was modified less than 10 s ago. What nib cannot tell is a command that rewrites such
    a file without a redirect: its change is left out too.
  - A change nib cannot credit to the command is listed as `[changed while this command ran, by it or another writer:
    ...]`, counts only. Each call keeps what it reached (`reachIn`: the directory every command ran in, and the paths
    their arguments name, the bare root excepted) and the server keeps every call of every session that ran while
    another did (`Shell.writers`), and the engine when its `edit` and `write` last wrote each file (`WroteSince`).
    A change is the command's (`own`) when the command, or a job it started, reached the file, nothing of nib's wrote it
    since the call began, and no other call that overlapped it reached it. A writer outside the server is caught only
    beyond the command's reach, as when an agent in a worktree runs a command while the main checkout is merged.

### 5.7 Background work [B2]

- **`background: true`** runs the whole command as a job: its own `Runner.Subshell()`, its own process group, output to
  a log, stdin `/dev/null`. A log full at 64 MiB says so there and ends with the output's last 256 KiB, under a line
  saying how much lies between. It returns `[job 3 started; output: <log>]` at once.
- **`cmd &`** is rewritten before running into a job start for that statement, wherever it stands (`startJobs`): in a
  function body, a `$(...)`, or the statement of another job too, so mvdan's own background runs, which no `wait`,
  `kill` or `jobs` would know, never happen. The statement runs in a copy of the interpreter the `&` ran in at that
  moment, a function's local variables included, as bash forks, with the same log and process-group handling. The
  call handler starts it, where the output is the statement's, and sets `$!` through `eval`.
  - `$!` is rewritten to the job's spec, `%3`, which nibash's `kill` and `wait` accept. The description states this
    difference from bash.
  - **Its output** goes to its log, and, as a bash job prints where its shell does, also where its statement printed, in
    whole lines (mvdan's `echo` writes the newline apart, which would interleave two jobs' lines): into the call's
    output while the call runs, so `cmd & wait` shows it, and into a pipe or file the statement printed to, which the job
    holds a copy of (`platform.Duplicate`) until it ends, so `{ cmd & } | grep x` reads it. Inside a `$(...)` it prints
    to its log only, where bash's substitution would wait for it; the description states this.
  - The call returns when its foreground part ends. Jobs keep running, and the call ends with
    `[job %3 runs on; its output from now on goes only to <log>]` for each job it started that still runs (one a kill
    is ending gets 200 ms to end first).
- **A job is a shell of its own**, as a bash subshell starts with an empty job table: it knows only the jobs it started,
  for `jobs`, `wait`, `kill %N` and `disown`, while a call of the session's shell knows every job of the session but its
  own. A job's shell keeps the signals its starter ignores and drops its traps.
- **Past the call's timeout** the foreground part is not stopped: it goes on as a job. The call returns the output so
  far, with `[nibash: still running after 2m0s; it goes on as job %4, output: <log>; wait %4 or kill %4]`; the sink
  writes what it held to the job's log and sends everything later there, so the log has the whole output from the start.
  The call's process groups join the job. Only that output so far renders under the request's context: what runs on
  keeps the run's own, since the request's ends with the answer (nib's own commands after a `wait` that went on as a job
  once failed with `context canceled`).
- **`jobs`** is bash's with nibash's form: `[1]+ Running  sleep 30 &  (output: <log>)`, `Stopped` when every program the
  job still runs is stopped (waitid without reaping on Linux, the kernel's process record on macOS), and
  `Done (exit N)`. `-l` adds the process groups it runs, `-p` prints the job's spec, as `$!` does, so `kill $(jobs -p)`
  works, `-r`, `-s` and `-n` keep the running, stopped and untold jobs, and `-x` runs a command with each job spec
  replaced by the job's process group. Listing a job that ended tells its end.
- **`wait`** is bash's: job specs and pids, a pid naming a job's program as `jobs -l` lists it (the job keeps the last
  256 programs' statuses), `wait PID` of anything else is `pid N is not a child of this shell` with 127, `wait` with no
  ids waits for every job of the shell and returns 0, `-n` returns as the first of them ends, with its status, `-f` is
  taken, and `-p VAR` names the job or pid whose status it returned (the `CallHandler` rewrites it into the wait and an
  assignment, since a handler cannot set the shell's variables). A call that only waits gets the longest timeout unless
  it asks for less, and past it stops waiting rather than go on as a job that waits for jobs, with one note naming the
  jobs that run on (`[job %4 still running after 10m0s; wait %4 again]`); a `wait` its call stops ends with status 130,
  as bash's does when a signal interrupts it, one its call's halt stops with the halt's status, and one in the shell a
  signal its trap takes stops with 128 plus the signal's number. A call still in its request is no job, as one a client
  moved to its own background list is: a `wait` that finds no such job, or no running one, while another call of the
  same agent runs adds a note after the output, `[no job %2 to wait for: the call "..." still runs as a call, not a job,
  and its result comes back to that call]`, with the command shortened to 60 characters. It is nib's own line, so it
  shows when the command sends `wait`'s message to `/dev/null`; that message and the exit status stay bash's.
- **`disown`** takes jobs from their shell's table (`-a`, `-r`, specs or pids), so nothing names, reports or ends them
  at the session's end, as bash's sends a disowned job no `SIGHUP`; `-h` keeps one listed but running past that end. A
  job whose program outlives nib goes on; the shell statements after it end with nib.
- **`fg`, `bg` and `suspend`** say there is no job control, as bash running a command line does.
- **`kill`** (`kill.go`) is bash 5.3's builtin: `-s SIG`, `-n NUM`, `-SIG` (only the first such word, so `kill -9 -1234`
  signals group 1234), `-sNAME`, `-nNUM`, `--`, and `-l`/`-L` with bash's table, a number's name (an exit status past 128
  standing for its signal) and a name's number. Signal names take any case, with or without `SIG`; `EXIT` is 0, and
  `RTMIN+N` and `RTMAX-N` name the real-time signals as the system's C library numbers them: on Linux from 34 for glibc
  and from 35 for musl, read from the program interpreter `/bin/sh` names, and FreeBSD's and NetBSD's. Job specs are
  `%N`, `%%`, `%+`, `%`, `%-`, `%STRING` and `%?STRING`, among the jobs the shell knows, and the last four among those
  bash would still hold (running, or their end not told yet). Messages and exit status are bash's: each target that
  fails is named, and the status is 0 once one target got the signal. A job that ended is no target
  (`%N: job has terminated`), so `while kill -0 %N` ends. `kill`, `jobs`, `wait`, `trap` and `disown` are nibash's
  through `builtin` and `command` too.
  - **A job's signal** goes to every process group the job started, and after SIGTERM or SIGHUP SIGCONT to a stopped
    one, as bash sends it (to each where the OS does not tell what is stopped). The job's shell meets the signal as its
    traps say: by default one that ends a process halts it, as it would end bash's subshell, but the program takes the
    signal as it will: a server reloading on SIGHUP goes on.
  - **The shell is the call.** nibash's shell is no process: `$$` is nib's pid, and nib's process group is mostly its
    client's (Claude Code starts its servers in its own group), so bash's meaning of these targets would reach nib and
    the client. `kill $$` and `kill 0`, `kill -- -PGRP` of nib's own group or `kill -0` of them, reach the call whose
    command line runs `kill` (the root of a job's) instead, which meets the signal as its traps say (Traps, below). By
    default a signal that ends a process halts that call as a failed `cd` does (section 5.5), with
    `[kill sent SIGTERM to the shell, so nothing after it ran]` and 128 plus the signal's number; not SIGQUIT, which bash
    ignores, nor a signal that stops a process, since a stopped call would only hang. `kill $$` reaches the shell, not
    its subshells, which go on; `kill 0` reaches them too, and the programs the call still runs and the jobs it started,
    as members of the shell's group. A kill from a job or a subshell that ends the shell while the call waits for a
    program returns the call at once, as bash would die then: what it still runs goes on as a job, with
    `[kill sent SIGTERM to the shell, so nothing after it ran; what it still runs goes on as job %4, ...]`. The job of a
    call that ended finds no shell: its `kill $$` fails with `No such process`.
  - **Refusals.** `kill -1` (every process), the pids of nib's client and of the relay between the two (section 8), and
    the client's process group are refused with a message naming why, unless the signal is 0, which only asks whether
    they exist.
- **Traps** (`trap.go`) are bash's `trap`, `-l`, `-p` and `-P` with bash's quoting, names and messages. A trap on a
  signal runs when a kill sends its signal to the shell: at the shell's next command, as one eval of the trap and the
  command quoted so the trap's `exit` ends the shell first, or, when none comes, as the shell exits; a `wait` in the
  shell returns at once with 128 plus the signal's number. `trap ''` ignores a signal, and the programs the shell starts
  inherit that (section 5.5). The `EXIT` trap is nibash's own: each shell's command line starts by making nibash's end
  command mvdan's `EXIT` trap, which mvdan runs as the shell exits however it does; that command runs the signals' traps
  still waiting and then the shell's `EXIT` trap, except after a signal bash dies of without running it (SIGKILL, the
  real-time signals, `SIGPROF`, `SIGIO`, `SIGPWR`, `SIGSTKFLT`; `trapsOnDeath` names those it runs it for). A subshell's
  statements end with nibash's leave command, and its `exit` runs through it too, so the `EXIT` trap a subshell set runs
  as it ends, with `$?` its status, as bash runs it and mvdan, which runs a shell's only, would not. mvdan runs `ERR`
  traps. `DEBUG` and `RETURN` traps, which it cannot run, are refused rather than set to never run.
- **Reporting:** finished jobs are reported at the top of the next nibash result (`[job 3 finished, exit 0]`), since MCP
  cannot notify on its own; a `wait` that saw a job end tells it, so no result repeats it.
- **Pushing a job's end.** Claude Code's channels let a server put a message in the session's conversation
  (`notifications/claude/channel` with `content` and `meta`, under the experimental capability `claude/channel`): it
  shows as `<channel source="nib" job="1" exit="0">`, wakes an idle session and joins a running turn at its next
  request. Claude Code takes it only from a server its command line names in `--channels` or
  `--dangerously-load-development-channels` (`server:nib`, or `plugin:nib@MARKET`) and tells the server nothing, but it
  passes its environment on: the launcher that names nib's channel sets `NIB_CHANNEL=1` (claude-capture does), and nib
  declares the capability only then. nibash leaves `NIB_CHANNEL` out of the programs it starts, so a Claude Code started
  inside the session does not take it for its own. nib writes the notification on its connection, as the SDK sends no
  method it does not know.
  - Claude Code registers a channel only on a connection of a revision before 2026-07-28 (on 2026-07-28 its debug log
    says "connection negotiated a modern protocol revision with no unsolicited notification path"), so a server with a
    channel offers only the earlier revisions and the session speaks 2025-11-25. There the SDK turns nib's input
    requests into elicitation and roots requests as before multi-round trips, and Claude Code still sends the
    `claudecode/toolUseId` the hook's records are matched by.
  - Only Claude Code's main agent is pushed to: a message pushed while a subagent runs lands in the main conversation,
    and none ever reaches the subagent (tried with background agents, which are all Agent calls in Claude Code 2.1.303:
    `run_in_background: false` still starts one in the background). So a call gets a way to push only when nib's hook
    filed it and found no subagent; a subagent's jobs, and every job without the hook, keep the next call's report.
  - Pushed are the ends of `background: true` jobs and of calls that went on as jobs at their timeout, not of `cmd &`
    jobs, which are servers and helpers more often than results. The job's note says its end comes as a message.
  - The message is the report line, then what nibash shows of what the job printed after its call returned (the
    detached call's lines are left out and named), shaped as long output is, with the call's description as purpose.
  - The end is told once: a push claims it, a `wait` running on the job keeps it from being pushed, and a push that
    fails leaves it to the next call's report.
- **Timers.** The same channel carries the `timer` tool's messages: one sent every so many minutes, or each time the
  session has been idle that long, which is what keeps a prompt cache warm without a cron's fixed minutes. The tool is
  registered only when the channel is on and refuses a call that has no way to push, a subagent's above all, in words
  that tell it not to retry: a subagent is given the tool list, and its timer's message would land in the main
  conversation. What idle means is the server's `activity`: no nib call in flight (the mod's status polls aside), the
  main agent's turn ended, and the minutes since the last sign of work. The hook supplies what the server cannot see,
  through the session socket: `UserPromptSubmit` begins the main agent's turn, `Stop` ends it, and `PostToolUse` of
  any tool and agent is work (the main agent's also shows its turn runs). A user's interrupt ends a turn with no
  `Stop`, so an open turn counts as running only for 30 minutes after the last sign of it; a long call of another
  server's tool by a subagent, between whose start and end no hook speaks, looks idle. A sent message begins a turn.
  No `PreToolUse` for every tool was added: it would run beside the matchers for `Read` and nib's tools, twice a call.
- **Connection end:** jobs are killed when the connection ends, never sooner. A disowned one runs on: nib reads its
  programs' output through a pipe, which would end them with SIGPIPE once nib is gone, so as the session ends `cat`
  takes over each such pipe and goes on writing the log (`handOver`). A job's program never gets the stand-in for
  `/dev/null` that keeps a failure's first line, for the same reason.
- **Process groups:** a job forgets a program's group once nothing runs in it, since the system may give its number to
  another process: the leader's pid stays taken while the group lives, so a process there after the leader ended means
  the group is gone (`platform.GroupLeft`).
- **A redirect from a named pipe** waits for its writer no longer than its call or job runs (`openFIFO`).

### 5.8 Sandbox [M5, M8]

With `NIB_SANDBOX=1`:
- **Every interp handler is confined with the engine's resolver:** `OpenHandler` (redirects, `source`, `$(<file)`,
  `read <file`, `mapfile`), `StatHandler` (`test -e`, `cd`), `ReadDirHandler2` (globs). `cd` outside the roots is
  refused. Process substitution's FIFO in the temp directory and `/dev/null` and its kind are the exceptions; `/dev/shm`
  is not one.
- **nib commands** use the engine's confinement.
- **Real programs** run inside `bwrap` (`engine.Confined`):
  - `/` bound read-only, a tmpfs over `$HOME`, `/run`, `/tmp` and `/var/tmp`, then each `PATH` entry there, each
    directory in `NIB_SANDBOX_BIND` and each of nib's logs the command names bound read-only again. The sockets in
    `/run` (the user's D-Bus, systemd, container engines, nib's own) would each start or read something outside;
  - the roots bound read-write, a `/dev` of its own, no network unless `NIB_SANDBOX_NETWORK=1`;
  - the git nib runs to read `path@REV` is confined the same way, with the roots read-only: what a program wrote to
    `.git` can name another repository;
  - the toolchain works while the user's files outside the roots stay hidden;
  - without `bwrap`, as on every OS but Linux, nib refuses to start in sandbox mode unless `NIB_SHELL=0`.

AGENTS.md's sandbox rule gains this paragraph: system directories are readable by real programs.

### 5.9 Command rules

A repository forbids commands in its `nib.json` (`rules`; `names.ConfigFile` is the one place the file is named). An
entry is exact (`program`, a name or list matched by base name, with an optional `args` regular expression over the
arguments joined by spaces, an optional `piped`, and a `why`) or vague (`rule`, text, with an optional `match` regular
expression over the command as written, without which it is always asked, optional `program` and `args` that ask it only
of a call running such a command, and an optional `why`); a wrong one makes the file's rules unreadable, which refuses
every call under it, naming the file. `rules.go` checks a parsed call before anything runs, background calls included:
- **What it finds:** every `CallExpr` the AST holds, behind wrappers (`env`, `timeout`, `nice`, `xargs`, `sudo` and
  others, skipping their options and an option's value), in `find -exec`, the script a shell or `source` is given
  (`bash ./gradlew` is `gradlew`), `git` with its own options left out (`git -C dir push`), and the scripts of `sh -c`
  and `eval` whose words are literal.
  A word known before running (literals, quotes, `~` and `~name/`) is its value; any other keeps its source text, so an
  `args` pattern cannot match an expansion, which the vague rules can still catch.
- **Piped (2026-12-26):** the scan follows where each command's output and errors go (`flow`): into a pipe in an earlier
  stage of a pipeline, a group or shell script in one, `<(...)` and `>(...)`; not in the last stage, `$(...)`, or
  behind a redirect to a file. `piped` makes a rule exact though it has a `rule` text, which is then only its wording:
  an older nib, which skips the key it does not know, asks the model about it, where without the text it would refuse
  every run of the program. Over the 15,479 verdicts of one machine's ledger, zenit's rule against piping `zenit-dev`
  refused 359 calls: this finds the 156 that piped it, none of the 181 that ran no `zenit-dev` at all but read a file
  below `.zenit-dev/`, and none of the 22 that sent its output to a file. A pipe behind a program an expansion names
  passes, as a running command does not know where its output goes.
- **Where:** the nearest `nib.json` holding rules at or above the call's directory and at or above each directory a
  literal `cd` names; a `cd` only roughly says where later commands run, so every found file's rules apply to the whole
  call. Under the sandbox only files inside the roots count.
- **As it runs,** each command is checked against the exact rules once more with its words expanded (`ruled`), under the
  `nib.json` of the directory it runs in, which `cd "$d"` may have changed. One a rule names does not run and ends the
  call, which says so; what ran before it ran.
- **Exact rules** refuse at once. **Vague rules** whose `match` finds nothing in the command text, or whose `program`
  the call does not run, are dropped; the rest go to the decision model as one `noul` question per rule, and none at all
  asks no model (`decider.RuleJudge`, the same models, endpoint, cache and observers as the decider; the band shows a
  `rules` card), with the whole command, the programs the scan found and its directory, but not its description: over
  112 commands asked again under other descriptions no verdict changed, and without it they are one question to the
  cache. A rule counts as broken from `RuleThreshold` (0.7). With no decision model, or when every model fails, the
  command runs with a note, once per agent, file and reason.
- **A refusal** prints one `[nothing ran: ...]` line per broken rule and `[exit 126]`; nothing starts, no job is made and
  the finished jobs' reports wait for the next call. A refused call whose known words or `<` redirects name logs nibash
  wrote (`<pid>-output-N.log`, `<pid>-job-N.log` in the runtime directory) gets one line before `[exit 126]` pointing
  at `skim` for them, the cheap way to the answer it wanted from a pipe.

### 5.10 The interpreter

`internal/sh` holds a copy of mvdan/sh's `interp` and `expand` at v3.14.1 (BSD, its `LICENSE` beside it), as the
comparison with bash found some sixty differences that no handler could reach: quotes kept in assignments, `IFS` and
empty fields, arithmetic on arrays, descriptors past 2, `read` and `mapfile` options, `declare`, `=~`, what a failed
expansion ends, `set -e` in `$(...)`, `umask`. The first commit is the copy unchanged, so
`git diff 0414708 -- internal/sh` is all that differs from upstream. The parser stays the library's, which nibash uses
as it is. What nibash needs from the interpreter beyond handlers it asks for by options of its own: `TimeHandler`,
`SubshellEnd` (a subshell's `EXIT` trap), `PipeEnd` (links), `FuncSource` and `TraceName` (functions and `set -x` print
as written, not with nibash's markers), `Umask`, and `HandlerContext`'s `Runner`, `Files`, `Umask` and `Functions`.

## 6. Named directories

- **Syntax:** `~name/rest`.
  - Names start with a lowercase letter, followed by lowercase letters, digits, underscores or dashes. The same
    grammar applies to configuration, runtime definitions, saved names and names mentioned in user messages.
  - In nibash it is tilde expansion, provided by an `expand.Environ` wrapper whose `Get("HOME name")` answers and whose
    `Each` never lists it. So children and `env`/`export -p` never see it [M4].
  - Quoting suppresses it, exactly as in bash. The instructions say to leave `~name/` paths unquoted in nibash [M7].
  - A shell nibash starts with `-c SCRIPT`, directly, behind `timeout`, `env`, `nice`, `nohup`, `stdbuf`, `setsid` or
    `xargs`, or in `find -exec`, knows no names, so nibash parses SCRIPT with the same parser and expands each `~name/`
    where it would expand it itself, quoting the directory where the shell would read it otherwise. It does so on the
    program's final arguments, so a script made at run time (`bash -c "$(declare -f f); f"`) counts too; a wrapper
    whose options it cannot read for certain, a script that does not parse and an undefined name stay as they are.
  - In `read`, `grep`, `find`, `edit` and `write` arguments and in patch headers, a leading `~name/` resolves the same
    way. An existing literal path wins, as with selectors.
  - `~/` stays the home directory.
- **Display:** every path nib prints uses the deepest named directory containing it, else the path relative to the
  server's directory, else the absolute path. Program output is never rewritten.
  Only a path an answer prints counts toward naming a folder: a file nibash opened, whose rows a later stage of the
  pipeline dropped or a file took, is asked for its display form (`Source.Display`) by nothing. The terminal counts the
  files of all its rows before it prints the first, so a name they earn holds for every header.
- **Sources:**
  1. `nib.json` in the server's directory:
     `{ "directories": { "orm": "zenit/src/server/java/be/elevenways/zenit/server/orm" } }`.
  2. Automatic, unless `nib.json` sets `"autoDirectories": false`:
     - Each JVM source root below the server's directory (`src/<set>/java` or `src/<set>/kotlin`, at most 8 levels down,
       skipping ignored and hidden folders) contributes one name for its package prefix: the longest chain of
       single-child directories below the source root.
     - The name is the module directory's name, plus `-<set>` unless the set is `main`.
     - Only prefixes whose path relative to the server directory is 24 or more characters get a name, and at most 16
       names are automatic.
  3. Name conflicts:
     - A name that is a user on the machine or does not match `[a-z][a-z0-9-]*` is skipped. That also keeps clear of
       `~+` and `~-`.
     - A clash between the config and an automatic name keeps the config's.
     - Two automatic names that clash get the parent directory's name prefixed.
- **Announcing:** the server instructions end with the table, one line per name, then, with nibash offered, one line on
  `hash -d`, also with no names. They stay under 2048 characters; when the table does not fit, the longest prefixes win.
  Subagents are not given the server instructions, so a subagent's first nib call starts with the same block, built from
  the names it has (the table's and the ones it inherited).
- **Identity:** a named path resolves to the same canonical path, so tags, seen lines and sandbox checks are unaffected.
- **Scope:** named paths mean nothing outside nib and nibash (commit messages, other tools). The instructions say so.

## 7. Existing tools

Apart from the display form of paths, `read`, `grep`, `find`, `edit` and `write` behave as before, and their
descriptions do not change.

- **Argument names** (`internal/server/argnames.go`): a tool's schema is the one list of what it takes. A name it lacks
  is compared without case, dashes and underscores, then looked up among the names other tools have for the same thing;
  one with a single meaning is read as that, with a note. The rest are named, never dropped untold: `read`, `grep`,
  `find`, `skim` and `nibash_status` answer with a note, while `edit`, `write`, `nibash` and `timer` refuse the call
  unless it does the same without the argument (`description` on an edit, or a value of `false`). A hosted provider
  judges its own.
- **Folders' instructions** (`internal/engine/foldernotes.go`): each call's context collects the files it showed lines
  of or changed, and the server adds what `FolderNotes` makes of them after the answer, also after an error, but not
  when the call pauses for the client, which sends it again. Shown is not a flag: the lines added are recorded as known
  content of the file, as a plain read's are, so the snapshot store's own rules decide when they come again (a dropped
  context, a fork's moment, a restart, a changed file), and an agent that read the file itself holds it too. Files that
  are only named are a lesson taught once. A worktree below the project holds the project's own instructions again, so a
  file with the same text as one of those is left out. What an answer adds is bounded by 24 KiB and by what the client
  still shows whole: Claude Code saves a text result over 50,000 characters to a file, where a full read of 40 KiB would
  go with it, and cuts the middle out of an error over about 11,000, where instructions recorded as known would be lost.
  A model takes text in a tool's answer for data, so the server instructions give what is added the standing of the
  project's own `CLAUDE.md`, and the line before it says so again, as subagents never get the server instructions; it
  also asks for a check of what was already changed, since an edit lands before its answer adds the rules for it.
  The globs of Claude Code's `claudeMdExcludes` (`internal/setup/excludes.go`) are held against a file's path and what it
  links to (`internal/engine/excludes.go`) before it is opened. Claude Code matches them with picomatch and its option
  `dot`; nib's matcher is mvdan's `pattern`, and a test pins picomatch's answers, `[!x]` as a class that is not negated
  included. Of two known differences, a `!(...)` group matches nothing in nib, and parentheses without an operator stand
  for themselves, where picomatch takes them for a group.

## 8. Setup and the hook

nib owns the shell, so the 780-line shell-parsing hook goes away.
- **What `nib setup` adds** (only what is missing; the one thing it removes is a stale `MultiEdit` rule):
  - To `.claude/settings.local.json`, or user settings with `--user`: `permissions.deny` for `Bash`, `Grep`, `Glob`,
    `Edit` and `Write`, next to the server registration and approval it already writes. `NotebookEdit` stays, with
    `Read`, for notebook cells. A `MultiEdit` rule an earlier setup added is removed: Claude Code 2.1 has no such tool
    and warns `Permission deny rule "MultiEdit" matches no known tool`.
  - The hook, under two matchers: `Read`, and `mcp__nib__.*` for nib's own tools. An existing nib hook entry counts for
    each tool its matcher selects (plain names split on `|` or commas, else a regular expression), so an older entry for
    `Read` gets only the second one added.
  - Claude Code documents that a bare tool name in `permissions.deny` "removes the tool from Claude's context entirely",
    that "deny rules block in every mode, including `bypassPermissions`", and that list settings from several files are
    combined.
  - For OpenCode 2, in `opencode.json`: the server under `mcp.servers.nib` with `codemode: false` (OpenCode 2 otherwise
    offers an MCP server's tools only inside code mode), plus deny rules
    (`{"action", "resource": "*", "effect": "deny"}`) appended to `permissions` for `shell`, `read`, `grep`, `glob` and
    `edit`. An action already named by a rule in `permissions`, or by OpenCode 1's `permission` or `tools` (which
    OpenCode 2 still reads, mapping `bash` to `shell` and `write` and `patch` to `edit`), keeps its setting. An OpenCode
    1 `mcp.nib` moves to `mcp.servers.nib` as OpenCode 2 would convert it. No allow-all rule is written: that would
    allow every other tool too.
- **Side effects of denying `Bash`** [M6], stated in the README:
  - a skill's `!` command lines fail the permission check ("Shell command permission check failed");
  - subagents inherit the deny;
  - nibash is the shell for both.
- **`nib doctor`** (`cmd/nib/doctor.go`) checks rather than changes. What setup would add comes from setup's own dry
  run, so the two never disagree; the environment is that of the registration Claude Code uses first
  (`setup.Registrations`, with `${NAME}` filled in); the key's limit is OpenRouter's answer; how long no model
  answered is read from the ledger. The running servers are asked over their session sockets (`server.Running`): each
  tells its version, folder, alerts and whether its program file was replaced since it started, and one from before
  doctor refuses the question, which tells its age.
- **Alerts** are what is wrong with nib that only the user can put right: a refused model, a provider that did not
  start, a hook that told nothing in ten calls. `nibash_status` gives them (`Alert`, with an id that stays while the
  trouble does), and the mod toasts each id once. A new process takes up the refusals at the end of the ledger, so a
  session that starts with a spent key tells so at its first call; it still asks the models, as the key may have been
  topped up.
- **What nib itself holds.** On 2026-12-25 eight servers held 2.6 GB, one of them 1 GB after 14 hours and another 0.8 GB,
  where a new one takes 25 MB. Three things made it so:
  - Every ended call stayed, with its output, for as long as any call that began before its end still ran, since crediting
    a file's change to a call (`attribution.go`) looks at what ran beside it. With an hour-long job always running that is
    every call: 30 calls of 1 MB left 114 MB. What crediting needs is now apart from the call (`run`).
  - Every job stays in its table, and held the call that ran it and the one that started it. A job lets go of its call as
    it ends, and a call of its output once it answered.
  - gotreesitter pools its arenas for the next parse and never frees them: 60 reads of declarations in files of up to 1 MB
    left 260 MB. Go also lets the heap grow to twice what lives in it, garbage of the pools' size included. 15 seconds
    after a call nib drains the pools and gives the free pages back (`internal/server/memory.go`), a round at most every
    15 seconds, so also in a session that never rests. The same load now ends at 116 MB where it ended at 808. A lower
    `GOGC` was tried and left out: it took 5 to 8% more processor time and hardly lowered the peak.
- **Refused calls** are logged for `nib stats tools` (`internal/refusal`), as it took reading a month of transcripts to
  learn which refusals agents meet and whether they were right: of 451 refusals of moved lines, 186 were followed by
  other line numbers. The server holds a refusal until the same agent's next call of the tool ended, or it closes, and
  writes one line. The refusals are the engine's error texts, which name paths and quote files, so a reason keeps only
  words of nib's own messages, a list a test takes from the sources; what is not on it, or is quoted, prints as `...`.
- **Built-in `Read`** stays enabled in Claude Code for PDFs and notebooks.
  - `nib hook` now only refuses `Read` of anything else, naming the exact `mcp__nib__read` call. Any other tool passes
    untouched, so an older install whose matcher still lists `Bash` behaves correctly [missing].
  - An unchanged resend runs.
- **What the hook costs.** Claude Code starts it before and after every tool call, and of its 12 ms some 9 went to
  setting up packages it never uses. It now runs in the init of `internal/hookmain`: Go sets packages up in the order of
  their import paths, each once its imports are, so a package that imports little runs before the engine, the grammars,
  the shell and package `net` are set up, and exits. That is why `platform.AskSocket` makes the socket calls itself on
  Unix. It takes 4.5 ms, 2 of them any Go program's. The end of a tool call waits 300 ms at most for a server that
  hangs.
- **The relay** (`internal/relay`). A session lost its tools for good when the kernel, out of memory, killed its server:
  interactive Claude Code 2.1.354 starts a killed server again but goes on refusing its tools (`No such tool available:
  ... has disconnected`) until the user reconnects it; `claude -p` recovers by itself. So what a client starts as `nib`
  is a relay, and registrations stay as they are: no arguments, or `--provider` first, mean the relay, which runs the
  same program as the server below it.
  - It passes lines on as they are, and reads of each only the id and the method. The `initialize` request and the
    `initialized` notification are sent again to each later server, whose answer the client does not see; it gets
    `notifications/tools/list_changed` instead, as that server may be a newer nib. On protocol 2026-07-28, which has no
    handshake, nothing is repeated and nothing sent unasked.
  - A `tools/call` the dead server had is answered with an error, never sent again, as it may have run. Any other
    request goes to the next server, but to no third when each died soon after its start.
  - Every server numbers its own requests (roots, elicitation) from 1, so the client gets them as `nib-ROUND-ID`: an
    answer to a dead server's question must not pass for one to the next's.
  - A server that lived 30 seconds is replaced at once, one that did not after a pause that doubles from 250 ms to 30 s.
    Eight in a row that say nothing to what they were asked end the relay, and one that exits before its first word
    does at once, as with a wrong flag.
  - Signals go on to the server, and the relay ends with its status. A killed relay closes the server's input, which
    ends it.
  - The server's parent is the relay, so the client's pid comes in `--relayed=PID` (`platform.Client`): the session
    socket's name, `$PPID` and what `kill` refuses mean the client. A flag rather than a variable, which the programs
    nib runs would inherit.
  - It runs in its package's init, like the hook, and holds 2 MB of its own beside a server's 25 and more, so the kernel
    hardly ever picks it.
- **A subagent's first call** needs its spawn moment from the parent's transcript, which can hold hundreds of megabytes.
  The hook reads the last 256 KiB, and four times as much again until the call's message and an earlier one are in what
  it read (`spawnMoment`): 8 ms where parsing all of 174 MB took 1.3 s.

## 9. Tests and parity

- **Conformance:**
  - `test/engine.test.ts`, `test/server.test.ts` and the engine parts of `test/patch.test.ts` keep their assertions.
  - `test/support/engine.ts` provides an `Engine` with the same methods that drives the binary over stdio MCP:
    - one process per fixture and session name;
    - `ctx.roots` served as MCP roots, `ctx.authorize` as elicitation;
    - an aborted signal sent as `notifications/cancelled`;
    - `ctx.sandbox` as `NIB_SANDBOX=1`, `ctx.directory` as `NIB_DIRECTORY`.
  - A TypeScript `fileTag` stays as a test helper for the 52 uses [m4].
  - Internals the tools cannot reach (`SnapshotStore` limits, `parsePatch`) move to Go unit tests with the same cases.
- **Go unit tests:**
  - tag vectors, the jsdiff corpus, snapshots, the patch corpus, named directories;
  - stage classification, record links (origin survives filters, an early-ending reader frees the writer, the registry
    empties), each nib command's semantics against GNU on the implemented options;
  - the renderer (budgets, facts, collapsing, binary output);
  - process-group kill, `WaitDelay`, jobs (`&`, `$!`, `kill`, `jobs`, `wait`), the sandbox.
- **Against bash:** `TestNibashRunsScriptsAsBashDoes` runs each script of `testdata/bash/shell.txt`, `commands.txt` and
  `forms.txt` (some 820, parted by `###`) in real bash and in nibash, each in a folder of its own that `setup.sh` fills,
  and compares standard output, taken as nibash's commands wrote it before it is laid out as rows, and the exit status.
  A known difference stands under `# differs: REASON` and fails the test once it is gone, so the list of them stays
  true; `# bash 5.3` marks a script that needs that version. It runs on Linux with bash 5.
- **Corpus:** the 197k real commands from `research/` are parsed with mvdan's parser, and the share that parses and the
  share run as nib commands are reported. It is a measurement, not a gate.
- **Benchmark** [M5]:
  - `bench/` builds the binary into `bench/.cache/nib` and launches it, and the nib identity hash covers the Go sources.
  - The two existing modes keep their meaning: without `--shell`, both modes have no shell, and nib mode starts nib with
    `NIB_SHELL=0` so nibash is not offered.
  - The existing `--shell` series becomes the shell comparison: harness Bash plus built-in tools against nibash plus nib
    tools.
  - `SETUP` is bumped. Paid runs need the user's go.
- **Commands:** `go test ./...`, `go vet ./...`, `bun test` and `bun typecheck` must pass.

## 10. Distribution

- `go install github.com/11ways/nib/cmd/nib@latest` (private module: `GOPRIVATE=github.com/11ways/*`, git over ssh).
  From a checkout, `./install.sh` builds and installs into `~/.local/bin`, or the absolute directory set by the `GOBIN`
  environment variable. The POSIX shell script requires Go, works from any working directory, prints the installed
  version, points out a missing or shadowed `PATH` entry, and reminds the user to restart the client's nib MCP server.
- `nib --version` and the MCP server report the release version (`v0.2.0`, defined in `cmd/nib/main.go`), the short
  commit when available and `+dirty` for a modified checkout. A matching Git tag must be pushed for Go to resolve a
  published release with `@v0.2.0`.
- zenit-workspace's bootstrap no longer carries the `ensureNib` step drafted for the Bun version (it was never committed
  and has since been dropped), so nothing there changes; a step would now run `go install` and `nib setup`.
- Documentation rewrites [m9]: AGENTS.md's Stack, Commands, Layout and rules (hook rule replaced, sandbox paragraph
  added), and the README's tool, setup, hook and benchmark sections.

## 11. Decision model

Specified and implemented in `docs/design-decider.md`: the renderer asks the configured decider (keywords by default,
the OpenRouter decision model opt-in) which rows of a cut program output to show; it chooses only among real rows and
every cut is announced with its log lines.

## 12. Risks and open questions

1. **Fidelity to bash:** `coproc`, `DEBUG` and `RETURN` traps are missing, and what else differs stands in the comparison
   suite. A parse error is shown as such, and the corpus measures how often that happens. The interpreter is a copy, so
   what upstream fixes has to be brought over by hand.
2. **Tool-name habit:** models are trained on `Bash`; the shell benchmark series measures how they take to
   `mcp__nib__nibash`.
3. **Lost shell state:** a model that relies on `cd` or a variable from an earlier call finds it gone. The description
   says so, and Claude Code's Bash already drops everything but the directory.
4. **Quoted named directories** do not expand (bash semantics). The instructions say so; the alternative, rewriting
   quoted arguments, was rejected as lying. A shell's `-c` script is no exception: nibash expands names in it only where
   the script leaves them unquoted, as it would run it itself.
5. **Port regressions:** the existing suites run unchanged against the binary. A behavior that differs is either a
   failing test or untested.

## 13. Implementation notes

Where the implementation departed from the text above, deliberately:
- **Stateless calls.** The first build kept one interpreter per agent, with its directory, variables and functions, and
  ran an agent's calls one at a time. In use that cost more than it gave: a `cd` from an earlier call ran later commands
  in the wrong checkout; a directory deleted under the shell made every program fail to start (exit 126, where bash
  would run it); a call waited minutes behind a long build; and a build past its timeout was killed. Each call now gets
  a fresh interpreter, calls run in parallel, a call past its timeout goes on as a job, and forks no longer copy a
  shell. Logs are numbered per process rather than per agent, which also stopped two agents' logs from taking the same
  name.
- **Worktree subagents and the first-call note.** Builders spawned in git worktrees put `cd <their worktree> &&` before
  nearly every nibash call and gave every file tool absolute paths, since nib resolved them against the main checkout;
  three relative paths edited the main checkout. Nobody used named directories unless told, and subagents never saw
  them: Claude Code gives subagents the tool descriptions but not the server instructions. Now the hook files the
  `worktreePath` of a subagent's meta file with its calls, and that subagent's engine context and shell use it as their
  directory; the table's names inside the server's directory are moved into the worktree, and one the worktree lacks is
  dropped rather than left naming the main checkout. A subagent's first call starts with its directory, its names and
  the `hash -d` line.
- **A directory an agent keeps (`cd --keep DIR`).** Lanes of worktrees made outside Claude Code got no worktree from
  the hook, so builders there still needed absolute paths in every brief. The agent now says once where it works: the
  server's `directory` for a call is that pin before the hook's worktree, so nibash starts there and the file tools
  resolve there. It lives beside the agent's defined names (`names.Defined`): inherited by the subagents started after
  it, told in their greeting, and saved under the agent's lasting key. It is not a persisting `cd`, which was removed
  for running later commands in the wrong checkout: only this explicit form outlives its call. The server's names are
  not moved into the kept directory as they are into a worktree, since it need not be a checkout of the project. The
  directory the agent works in without a pin (its worktree, else the server's) takes the pin away, and from the
  `cd --keep` on the call's own `Directory` is the new one, so its closing notes name paths as later calls read them.
  - **Its directory gone**, no interpreter could start there, not even for the `cd --keep` that would move the pin, so
    the server looks before and after each call (`View.Settle`), drops the pin and tells the agent. A call that would
    act (`edit`, `write`, `nibash`) is refused then, once: its relative paths were meant for the lost directory, and
    running it from the main checkout is what the pin guards against. The call that deleted the directory tells of it
    itself, so the next one runs.
  - **The agent's context dropped**, the pin stays, as its names do, and the next call tells it again; when the agent was
    last told is saved with the pin.
  - **The hook** knows no pins, so the read it names in place of the built-in `Read` has an absolute path.
- **Roots.** A failed `roots/list` keeps the last list that worked; with none yet, the sandbox allows nothing instead of
  the server's directory (the second review's finding 2).
- **Asking the client (MCP 2026-07-28).** That protocol forbids a server's own requests (SEP-2322), so for clients on it
  a call that needs the roots or a confirmation ends with input requests and is sent again with the answers; answers of
  earlier rounds stay in the session under the request state. Older clients are still asked directly, since the SDK's
  fallback re-runs a call only once and one edit can need several confirmations. A call lists the roots it depends on
  before any work and confirms before staging, so a paused call has recorded nothing as seen; a REAPPLY token a paused
  call took is put back.
- **Panics.** A panic in any tool call becomes that call's error, and one inside a pipeline stage, which runs on the
  interpreter's own goroutine, becomes that command's error, so one bad input never ends the server.
- **Schemas.** The input schemas lost `$schema`, `minLength`, the 2^53 maxima and `additionalProperties`: nib reads
  arguments itself, recovering strings for numbers and booleans with notes, so the schemas only tell the model what to
  send. The five file tools and the instructions went from 8,131 to 7,428 characters; nibash adds 1,421.
- **Subagents.** Claude Code runs a subagent's MCP calls over its parent's connection, and sends only
  `_meta["claudecode/toolUseId"]`, so seen lines and nibash state were shared: a subagent's read let the main agent edit
  lines it never saw, and a subagent's `cd` moved the main agent's shell. The PreToolUse hook does see `agent_id` for a
  subagent's call, with the same `tool_use_id`, and finishes before the call is sent. So the hook, registered for
  `mcp__nib__.*`, files `agents/<tool_use_id>` (holding the agent id) in its private state folder, and the server takes
  it on the call's first round. Rewriting the call's arguments from the hook (`updatedInput`) would also carry the id,
  but it changes what the model sent and shows in the transcript, so the hook only reports. A file per id needs neither
  a channel to a server the hook cannot find, since one Claude session may run several nib processes, nor a Claude
  session id, since tool_use ids are unique. The agent keys the engine session (`agent:<id>`, the main agent stays
  `main`), and with it seen lines and `REAPPLY` tokens, and nibash jobs (per connection and agent, all ended with the
  connection, never sooner). Paused calls keep the agent of their first round, since the record is taken once. Roots and
  directory approvals stay per connection: they belong to the client and its user, not to an agent. Without a record
  every call is the main agent's, exactly as before; records left by calls that never came are pruned after 24 hours
  whenever the hook files one. What the hook files once for a whole session or subagent (when its context was dropped,
  when it was spawned) lives until 60 days after its last use instead: pruned like the rest, it left a session open for
  more than a day unhooked, its timers and job messages gone, as soon as another session started.
- **Forks.** Claude Code 2.1.301 forks with the Agent tool's `subagent_type: "fork"` (in `-p` mode only with
  `CLAUDE_CODE_FORK_SUBAGENT=1`); the fork gets a new `agent_id`, and its hook input carries `agent_type: "fork"` and no
  parent field, nor does `SubagentStart`, and its MCP calls carry only the tool_use id like any other. The parent is in
  Claude Code's meta file beside the subagent transcript,
  `<transcript_path without .jsonl>/subagents/agent-<agent_id>.meta.json` (`isFork`, `spawnDepth`, `toolUseId` of the
  parent's Agent call, and `parentAgentId` when the parent is a subagent), written before the subagent's first tool
  call; every subagent has one, forks or not. The hook reads it and adds a line `fork [parent]` (or `spawn [parent]` for
  any other subagent) to the record; it trusts depth 1 without a parent as the main agent and a deeper one only with a
  valid parent id, and a meta file whose `isFork` disagrees with `agent_type` or anything else leaves the subagent on
  its own. On the first call the server sees from a fork it copies the parent's snapshot session (`Store.Copy`: fresh
  version structs with filtered line sets, each placed beside its original in the LRU order); a server lock held for the
  seeding makes the fork's other calls wait for it. A fork gets none of its parent's jobs. `REAPPLY` tokens are not
  copied, since both could then apply one patch.
- **Spawn moments.** Seeding at the fork's first call gave it lines its parent read after the spawn, which are not in
  its context. The store now stamps each seen and known line, and each version, with the wall-clock time it first held
  it, and `Copy` takes an `asOf`: versions first held at or after it are left out, and of the rest only lines stamped
  before it; stamps travel with the copy, so a fork of a fork filters alike. The moment comes from the parent's
  transcript (the main `.jsonl`, or `subagents/agent-<parent>.jsonl`), not from a hook event: a PreToolUse record on the
  Agent call can come after a nib call in the same assistant message has already run, as the tools of one message may
  run in any order, and that call's result is not in the fork's context. Claude Code gives the fork the parent's entries
  up to the one before the assistant message holding the Agent call (`fork-context-ref.parentLastUuid` in the fork's
  transcript names it for a fork of the main agent; a nested fork's transcript copies those entries with their uuids).
  So the hook finds the Agent `tool_use` by the meta file's `toolUseId`, the first entry of that message (same
  `message.id`) and its `parentUuid`, and takes one millisecond past the latest `timestamp` of the transcript lines up
  to that entry, in file order, skipping lines it cannot parse: lines are appended as written, so all of them were
  stamped before the request that produced the message, every result in the context is among them, and every call
  outside the context started after that request. `api-request` lines, which would mark the request exactly, are written
  only in some modes (none in an interactive session's transcript), so they are not relied on. The hook files the moment
  in `spawns/<agent_id>` (also when it cannot tell one) so the transcript is read once per subagent, and records it as a
  line `at <unix ns>`. Without a moment the server copies the parent's state as it is at the first call, as before. No
  setup change was needed: the hook already runs for every nib call of a subagent.
- **Dropped contexts and held markers.** Seen lines are what the agent was shown, which after a compaction or a `/clear`
  is no longer what it has: an edit could anchor on a line it only saw before the summary, and a marker standing for
  rows it was shown would hide what it cannot see. So the store drops, per agent, every line seen or known before the
  moment its context was dropped (`Store.Forget`), as new versions so a call holding the old ones reads them unchanged,
  and keeps an empty seen set rather than an unrestricted one. Claude Code says when through documented hook events:
  `SessionStart` (every source: a new conversation, `/clear`, a resume and a compaction all start the main agent's
  context again) and `PostCompact` (with `agent_id` for a subagent). The transcript's `compact_boundary` record says the
  same, but it is not a documented interface, and reading every transcript on every call costs more than a small file
  per event. The hook keeps each agent's moments in `contexts/` and files the latest in `drops/<tool_use_id>` for every
  nib call, like an agent record; the server applies it after starting the agent, so a fork, which copies its parent's
  lines as of its spawn, also drops what the parent had seen before a compaction it inherited (the hook takes the
  parent's latest moment before the spawn). Tracking needs the session's `SessionStart` file: an older setup registered
  only `PreToolUse`, and there a missing moment cannot mean "never compacted", so such calls get no markers and edits
  work as before. The moment is taken as the hook runs, after the compaction; Claude Code keeps a tail of recent
  messages through a compaction (`preservedSegment`), but nib drops those lines too, which can only cost a re-read.
  OpenCode 2 appends a `compaction` message when one ends, so nib reads its latest per call. Markers (`[lines A-B
  unchanged since you saw them]`, or row-map rows `N~TEXT` for a run of up to 30, and for any run of lines known by
  content only, as a plain read shows them) replace runs of 3 or more rows held whole and unchanged since, found through
  the line map to every version the agent still holds; a marker says when its lines were seen before the last edit of
  the file by nib's own tools (`MarkerFor`, from the store's seen moments and the engine's write moments), since an
  agent reading after an edit would take it for the edit's result; the lines a marker stands for are recorded seen in
  the version shown, so anchoring is unchanged. Grep's match rows always print, since they are the answer and carry the
  match; edit responses show one kept row on each side of a change, which never makes a run, and the agent checks its
  range against them. An immediate repeat of the same call is how an agent asks for the rows again, besides `full: true`
  on a read.
- **Names in a user's message.** A handoff typed after a `/clear` keeps using the names of the session before it, and
  a message gets no notes of nib's, so `UserPromptSubmit` runs the hook too: it pulls the `~name`s out of the message
  (only those leave the hook) and asks the session's server, over the `nib shape` socket, which the main agent must be
  told, passing the latest drop moment it filed so the server forgets first; the answer goes back as
  `additionalContext`. The server tells a name the agent got before the drop, and gives the agent, as one it defined, a
  name another agent of the server or the learned file of an earlier session has. A `/clear` gives hooks a new session
  id but leaves MCP servers with the old one in their environment, so the session socket is not found after it; Claude
  Code's process id is stable, hooks see it as `CLAUDE_PID`, and a server under Claude Code is its child, so the server
  also listens on `session-claude-pid-<ppid>.sock` and the hook asks that second.
- **OpenCode sessions.** OpenCode 2 (`@opencode/cli` 2.0.30) sends `_meta["ai.opencode/sessionID"]` on every tool call
  and runs a subagent in a child session with its own id, over the one connection that serves every session of a
  project. One function names the caller for both clients: `opencode:<session id>` or `agent:<agent id>`, which is also
  the engine session; the shell key uses the same name. A forked session's parent is known to OpenCode's server
  (`GET /api/session/:id`), whose address and password an MCP child is not given (OpenCode removes
  `OPENCODE_SERVER_PASSWORD` from the environment tools inherit), but also to its database, which an MCP server finds
  the way OpenCode does since it inherits OpenCode's environment: `$OPENCODE_DB` relative to `$XDG_DATA_HOME/opencode`
  (else `~/.local/share/opencode`), else `opencode.db` there and the per-channel `opencode-*.db`. That works for a
  user's own setup and for the benchmark, which gives OpenCode, and so nib, its own `XDG_DATA_HOME`. nib opens it
  read-only with `modernc.org/sqlite` (`mode=ro`, `query_only`) once per session, on its first call. `session_v2` holds
  `parent_id` for a child session and `fork_session_id` with `fork_boundary` (`{"type":"through"|"before","messageID"}`)
  for a fork. OpenCode's projector copies the parent's settled `session_message` rows up to the boundary into the fork
  with their `seq`, times and data (an assistant row only once `time.completed` is set), and the fork's own rows start
  past the last copied `seq`. A tool call's result lives in its assistant row, which completes after it, and the
  parent's next message is created after that, so the moment is one millisecond past the latest `time.completed` (else
  `time_created`) among the fork's rows up to the last copied `seq`. A child session's moment is one millisecond past
  its creation. A parent session that never called nib is started first, from its own origin, up to 8 levels. A child
  session inherits only named directories; a fork also lines.
- **Named directories at runtime.** `hash -d name=dir` (zsh's form; bash has `hash -d name` only, which forgets a
  remembered command, and rejects a bare `hash -d`) is renamed by nibash's call handler, after expansion, to one of its
  own commands; any other `hash` runs mvdan's builtin. Definitions live in `names.Defined` in the server, per agent,
  each stamped like seen lines; an agent starts, at its first call, with its parent's definitions stamped before its
  spawn moment (all of them when the moment is unknown, none when the parent is). The engine context of every call
  carries a `names.View` of the caller: the server's table with the agent's names over it, read live, so a name works
  from the moment it is defined, also later in the same command. The server instructions keep listing only the table.
- **Subshells and named directories.** mvdan's background subshells (jobs, every pipeline stage but the last, process
  substitution) copy the environment through `Each` instead of keeping the parent environment, which lost the wrapper
  answering tilde expansion's `HOME name` lookups: `echo ~name/x | cat` and `echo ~name/x &` printed `~name/x`. The
  wrapper now also lists the caller's names as unexported `HOME name` variables, so every copy keeps them and programs
  never see them. The one place they show is `${!HOME*}`, which the tool description states.
- **Concurrent calls.** The SDK runs tool calls concurrently, and the snapshot store's maps were guarded only per path,
  so calls on two files could corrupt them (the race detector showed it on concurrent reads of different files); the
  store now takes a lock of its own.

Measured on 443,805 real shell commands (`NIB_CORPUS`): mvdan's parser reads 443,748 (the rest are mostly unclosed
quotes), and 323,344 (72.9%) run at least one nib command; `grep` 272,806 times, `head` 256,522, `sed` 108,447, `tail`
39,734, `rg` 32,410, `cat` 30,390, `wc` 17,290.
