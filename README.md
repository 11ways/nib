# nib

An MCP server that gives coding agents hashline file tools and shell,
based on [oh-my-pi](https://github.com/can1357/oh-my-pi)'s hashline format.

Reads and searches print a `[PATH#TAG]` header (a 4-hex hash of the whole file) and `LINE:TEXT` rows.
Edits have to be made using those line numbers, instead of repeating the old text.

The shell (named nibash) is a bash interpreter whose own `cat`, `grep`, `head`, `sed` and similar print the same rows
when being output to the model (outputs piped in to a file or other program remain the same as normal bash)

Lines printed by these tools are also marked as "seen", so the assistant can directly edit a file from grep results.

All of these features have been added to suit my needs and may or may not fit your workflow.

nib replaces a client's built-in file tools and shell.
`nib setup` configures Claude Code and OpenCode, but only Claude Code has been battle tested.

All the rest of the README is generated with Claude

## Requirements

- Linux, macOS, or Windows (but only Linux has been tested heavily)
- `rg` (ripgrep) on `PATH`
- `bwrap` for sandbox mode (Linux only)
- Go to build; Bun for the black-box tests and the benchmark

## Install

```sh
GOPRIVATE='github.com/11ways/*' go install github.com/11ways/nib/cmd/nib@latest
```

From a checkout, `./install.sh` builds and installs to `~/.local/bin` (or `$GOBIN`). Restart the client's nib server
after updating. `nib --version` prints the version.

## Setup

```sh
nib setup             # in a project folder
nib setup --user      # for every project
nib setup --dry-run   # show what would change
```

`nib setup` only adds what is missing, so running it again changes nothing. It writes:

- `.mcp.json`: the `nib` server.
- `.claude/settings.local.json`: approval of that server, nib's hook (for `Read`, nib's own tools, `SessionStart`,
  `PostCompact`, `UserPromptSubmit`, and `PostToolUse` and `Stop`, which tell the server when the session is idle), deny
  rules for `Bash`, `Grep`, `Glob`, `Edit` and `Write`, and an allow rule for `mcp__nib__nibash_status`.
- `opencode.json`, if the project has one: the `nib` server with `codemode: false`, and deny rules for `shell`, `read`,
  `grep`, `glob` and `edit`.

With `--user` the settings go to the Claude config folder's `settings.json` (`$CLAUDE_CONFIG_DIR`, else `~/.claude`),
the server is registered with `claude mcp add --scope user`, OpenCode's user `opencode.json` is updated if it exists,
and the nibash mod is installed. Files that are not plain JSON are left alone.

Denying `Bash` also breaks a skill's `!` command lines, and subagents inherit the deny; nibash is their shell.

These options are remembered in `~/.config/nib/setup.json` and apply to every nib unless its environment overrides
them; `--decider=`, `--summary=`, `--gateway=`, `--opencode=` and `--provider NAME=` clear them:

| Option | Effect |
| --- | --- |
| `--provider NAME=PROGRAM` | host a provider's tools ([Providers](#providers)) |
| `--decider KIND` | `fixed`, `keywords` or `openrouter:MODEL,...` |
| `--summary LIST` | summarizers for long output |
| `--gateway URL` | a gateway asked in OpenRouter's place ([Through a gateway](#through-a-gateway)) |
| `--opencode PROGRAM` | the OpenCode 2 binary `opencode:` summarizers run |

### Checking it

`nib doctor` checks nib as a session in the current folder gets it and changes nothing: the program and what it needs
on `PATH`, where Claude Code registers it and what `nib setup` would still add, whether the decision models answer,
what is left of the OpenRouter key's limit or whether a gateway takes nib's key and offers its models (one request,
which sends only the key), that each hosted provider starts,
nib's private folders, a stray `.git` folder that makes ripgrep apply the wrong ignore rules, and whether the running
nib servers are this nib. Each line is `ok`, `warn` or `fail`, with what to do, and the exit status is 1 when
something does not work. `CLAUDE_CONFIG_DIR` names the config folder to check.

### By hand

Any MCP client can run `nib` as a stdio server, started in the project directory or with `NIB_DIRECTORY` set. For
Claude Code:

```sh
claude mcp add --scope user nib -- nib
```

then deny `Bash`, `Grep`, `Glob`, `Edit` and `Write` in `settings.json`. Keep the built-in `Read` for PDFs and
notebooks. Leave out `alwaysLoad`: nib asks for it on its own tools, and on the server it would also load every tool of
a hosted provider into each session. `nib setup` takes it out.

In Claude Code, MCP edits get no inline diff approval, are not covered by `acceptEdits`, checkpoints or `/rewind`, and
hooks matching `Edit|Write` only run for them when they also match `mcp__nib__.*`.

## Tools

| Tool | Input | Purpose |
| --- | --- | --- |
| `read` | `paths[]`, optional `maxLineLength`, `plain`, `collapse`, `info`, `full` | Files, ranges, declarations, directories, images, revisions and SQLite tables. |
| `grep` | `pattern`, optional `paths[]`, `glob`, `ignoreCase`, `literal`, `before`, `after`, `mode`, `noIgnore`, `maxLineLength`, `skip`, `replace` | ripgrep search; match rows are edit anchors; `replace` previews a replacement. |
| `find` | optional `paths[]`, `glob`, `minSize`, `newer`, `sort`, `noIgnore`, `skip`, `limit`, `expect` | Lists files with line counts, sizes and ages. |
| `edit` | `input` (a patch, or `REAPPLY TOKEN`) | Edits, creates, copies, moves and deletes files. |
| `write` | `path`, `content`, optional `tag`, `append` | Creates a file, or overwrites one given its current tag; with `append: true` adds `content` at its end without a tag, as `PUT >$:` does. |
| `nibash` | `command`, optional `description`, `expect`, `timeout`, `background` | Runs a command in nibash. |
| `nibash_status` | optional `tail`, `view`, `restore`, `summaries`, `json` | Lists running commands and jobs as text rows, or with `json` as the JSON the mod reads (never as structured content, which Claude Code shows the model in the text's place), each `tail` from the last 64 KB of output with lines cut at 2000 bytes; used by the nibash mod. |
| `skim` | `paths[]`, `expect` | Reads long files (logs, test reports) for what `expect` asks, without edit anchors. |
| `timer` | optional `message`, `every`, `idle`, `once`, `cancel` | Only with nib's channel, and only for the main agent: sends it `message` later. |

`skim` is offered only with nibash. Tool arguments are lenient: numbers as strings and JSON lists sent as strings are
accepted with a note, and so is an argument under another tool's name that can mean one thing here (`path` for `paths`,
`offset` and `limit` as the line range of the one file read, `context` as `before` and `after`, `-i`, `output_mode`).
Any other name is told: a note says it was left out, and a call that edits, writes or runs something is refused where
the argument may have asked for less than the call does. No reply is written over 8 MiB: a larger one becomes an error
for its call, since Claude Code drops a stdio server that writes 16 MiB without a line break.

### read

```
[src/example.ts#3C4D]
1:export const enabled = false;
2:export const name = "example";
```

`TAG` is xxHash32 of the BOM-free text with trailing spaces, tabs and CRs stripped per line, masked to 16 bits
(identical to oh-my-pi's `file_hash`). A path may carry a selector:

| Selector | Reads |
| --- | --- |
| `path:A`, `path:A-B`, `path:A+N`, `path:A-`, `path:-N`, `path:A-B,C-D` | lines (`path:A:B` too, with a note) |
| `path:name`, `path:Type.member`, `path:a,b` | declarations, with their comments and annotations |
| `notes.md:## Setup` | a Markdown heading's section, to the next heading of its level or higher; the heading as its line reads or begins, whatever the case |
| `path#TAG` | what changed since that version (nib keeps the last 4 of a file, and up to 16 unless it is large) |
| `path@REV` | the file at a git revision; a folder gives the commit and its diff; `path@A...B` or `path@A..B` the diff between them, a folder's files first (`.@main...topic:Foo.java` for one file) |
| `file.db:TABLE`, `file.db:TABLE:-15`, `file.db:SELECT ...` | rows of a SQLite database file, or a read-only query |

Declarations are found with tree-sitter for Java, Kotlin, TypeScript, TSX, JavaScript, Go, Python, Rust, C, C++ and
Zig, and as blocks and snippets in Hawkeye (`.hwk`) templates.

Without a selector:

- Files over 500 lines or 20 KiB return an outline: real rows for top-level lines and first-level members. So does code
  whose whole read would print more than 12 KiB, with imports folded and lines you hold as markers, when its outline
  prints at most a third of that. Flat data (logs, CSV, JSON) returns its first 100 lines instead.
- Lockfiles, minified or bundled files and files in `node_modules/` or `dist/` over 4 KiB are skipped with their size.
- A SQLite database lists its tables, columns and row counts. A table, view or query that takes more than 5 seconds is
  stopped, and said to be. A copied database whose latest changes are still in its `-wal` file is read from a temporary
  copy, up to 256 MiB; nib never writes beside a database.

In Java and Kotlin, runs of 10 or more imports print as a package tree. A call's output is capped at 40 KiB, shared
fairly between its files. Lines over `maxLineLength` (default 2000) print as `[line N, chars 1-2000 of M]|...`, which
is not an anchor; values above 2 MiB clamp to that limit. Text files are limited to 8 MiB. Images (PNG, JPEG, GIF,
WebP) are returned as image content, scaled down to what the model sees; PDFs are refused.

- `plain: true` prints lines without numbers or tag, strips color codes and collapses repeats; it has no size limit and
  suits logs.
- `info: true` prints one line of facts per file: lines, size, longest line, line endings, age.
- Runs of 3 or more lines the agent already saw unchanged print as `N~TEXT` rows or one
  `[lines 40-120 unchanged since you saw them]` row; `full: true` prints them whole.

### skim

`skim` reads a file as plain lines and shapes it like nibash's long output, for the `expect` given (`did the build
pass; if not, which tests failed and why`). Rows are `N|TEXT`, numbered by file line, never anchors. Skimming again
with the same `expect` shows only lines added since; with another `expect`, the lines already shown are left out.

### grep

```
2 matches in 2 files

[src/login.ts#1F2A]
 4:import { session } from "./session"
*5:export function login(user: User) {
 6:  const token = session.create(user)
```

`*` marks matches; context rows default to 1 before and 1 after, at most 40 per page, given first to definitions; the
note under a page past that budget gives the read selectors of the other matches' context, one per file, as in
`a.go:12-20,45-50`. Pages hold 20 files (`skip` for more) and 20 matches per file (100 when one file matches). Every row
shown whole is an edit anchor.

- The search is `rg --hidden` without `.git/` (unless a `glob` names it), with ripgrep's `--engine auto`, so look-around
  runs on PCRE2. Paths ripgrep could not search, as for want of permission, are named.
- A text file with a stray NUL byte is searched whole. In a folder, a binary file that matches is only named, if a search
  through the binary files ends within 3 seconds; one named in `paths` gives its rows.
- Git's ignore rules apply inside repositories; a nested repository its parent ignores is still searched by its own
  rules. `noIgnore` turns ignore files off. A path named in `paths` is searched even when it is ignored, and a search
  that finds nothing says which ignored files match, if a search through them ends within 3 seconds.
- A path may carry a line selector (`app.log:1100-1250`) to search only those lines.
- `mode: "files"` lists matching paths; `mode: "count"` counts per file.
- Files over 8 MiB or still being written print `N|TEXT` rows, which are not anchors.
- `replace` (ripgrep's syntax: `$1`, `${name}`) previews changed lines as `>N|TEXT` rows and returns a token; `edit`
  with `REAPPLY TOKEN` applies exactly those lines.

### find

```
3 files, largest first

src/engine.ts (1796 lines, 84.2 KiB, 3m ago)
assets/logo.png (image/png, 12.0 KiB, 40d ago)
README.md (189 lines, 16.1 KiB, 1h ago)
```

Lists the files grep would search. `glob` filters by name, `minSize` (`20k`, `1.5M`) and `newer` (`30m`, `2h`, `3d`)
by size and age, `sort` is `path`, `size` or `modified`. Without `skip`, large listings show folders with their file
counts. Set `skip: 0` for individual files, then use the returned offset to continue. Pages hold at most 200 files;
each folder is printed once, with its files indented under it.

`limit: 20` targets 20 output lines, not 20 matches searched: it reduces the folder overview or individual-file page.
Counts and continuation notes may add a few lines. Values above 200 clamp to 200. Continuation offsets count files,
not folder headers or summary lines.

When a decision model or summarizer is configured, `expect` says what to locate or learn. With `skip` omitted, a
listing past the target (30 lines by default) can be selected or summarized from the complete filtered inventory,
not just its first page. The output links to that inventory as a saved log. A failed model, or one that needs every
file, falls back to the deterministic listing; explicit pages bypass model selection. No model is called without
`expect`. For example: `find {"paths":"src","limit":20,"expect":"where authentication is implemented"}`.

### edit

```
[src/greet.ts#3C4D]
PUT 2.=2:
+  return `Hello, ${name}!`
PUT >$:
+export const version = 2
[src/old.ts#9F3E]
MV src/new.ts
[src/dead.ts#1A2B]
REM
*** Add File: src/created.ts
+export const created = true
```

| Hunk | Effect |
| --- | --- |
| `PUT N.=M:` / `PUT N:` | Replace lines `N..M` (or line `N`) with the `+` rows below. |
| `PUT <N:` / `PUT >N:` | Insert before / after line `N`. |
| `PUT >$:` | Append at the end of the file; works without a tag. |
| `CUT N.=M` / `CUT N` | Delete lines. |
| `PUT N*:` / `CUT N*` | Replace / delete the block starting at line `N`. |
| `PUT >N*:` | Insert after the block starting at line `N`. |
| `PUT >N: FROM PATH#TAG A.=B` | With any `PUT`: copy lines `A..B` of the file at `PATH` in place of `+` rows. |
| `SUB N: OLD` | Replace text `OLD`, which occurs once on line `N`, with the `+` rows; a lone `+` deletes it. |
| `~TEXT` | Under a `PUT` or `CUT`: check that line `N` starts with `TEXT`; a second `~` checks line `M`. |
| `REM` | Delete the file (to the trash); of a symlink, the link alone. |
| `MV DEST` | Move the file after the section's edits; refused for a symlink. |
| `CP DEST` | Copy the file; the section's edits land only in the copy. |
| `IMPORT a.b.C, ...` | Add Java or Kotlin imports where the file keeps its own. |
| `*** Add File: PATH` | Create a file from the `+` rows. |
| `[PATH]` | A header without a tag; allows only `PUT >$:` and `IMPORT`. |

- Line numbers refer to the tagged output and are never shifted by earlier hunks. Hunks must not overlap.
- A hunk may only anchor on lines the agent has seen whole (in a read, grep, nibash rows or an edit response) or
  confirmed with a `~` check. Otherwise the edit is refused, showing those lines, with a token that applies it
  unchanged.
- `FROM` copies lines as they are before the patch, from another file or the same one (then `PATH#TAG` may be left out);
  `10.=20,30.=35` copies several ranges and `10*` a block. The lines are anchors as any others are: seen whole, under a
  tag that holds or can be rebased. With a `CUT` of them in their own file's section, they move without being sent again;
  the response says `[lines 41-91 copied from other.go:10-60]`.
- A stale tag is rebased when every anchored line maps to an unchanged current line; otherwise the edit is refused with
  the current content.
- A `SUB` whose old text is not on its line but once in the file applies on that line, with a note, when it is at most
  2 lines away and seen; further away or unseen, the edit is refused showing that line, and the same patch sent again
  (or its token) applies it there.
- Block ends (`N*`) come from tree-sitter in the languages `read` parses; elsewhere from indentation, with the line at
  the opener's depth that closes what it opens (`}`, `end`, `fi`, `done`, `esac`, `</ul>`, `{% endif %}`).
- Diff-style `-` rows that match the replaced lines are accepted.
- A patch that does not parse writes nothing. When its problems all lie in some files' sections, the refusal carries a
  token holding the other sections, so `REAPPLY TOKEN` followed by only the corrected sections applies the whole patch.
- Every section is checked before anything is written, and every file of a patch is written whole beside its place before
  the first one gets its name, so a folder that cannot be written in or a cancelled call leaves all of them as they were.
  Should one still fail after that, the error says what was written and gives its new tags.
- Each file is replaced atomically, keeping its BOM, line endings, final newline, mode, owner and, on Linux, access
  control list. New rows end as most of the file's lines do. Hardlinked targets are refused.
- The response gives the new tag and one unchanged row on each side of every change; rows the agent sent print as
  `[lines 40-46 as you sent them]`.
- The edit applies but warns when a range looks one line off, brackets stop balancing, the file stops parsing, a Java
  class is used without an import (giving the `IMPORT` hunk), a JSON file becomes invalid or repeats a key, or a YAML or
  TOML file stops parsing (with the line of its first error). Two Java or Kotlin imports of different names never look
  like one line off, however alike their text.
- A range that ended one line early (or started one late) takes in the kept line its rows repeat, with a note, only when
  that is certain: the brackets balance no other way, or the rows go on past it as a copy of the file's own lines would.
  A line the file repeats, or that closes a block, stays, since the rows may add one more of its kind.

### write

Creates a file with its parents, or overwrites one given its current tag. Overwriting keeps a CRLF file's line endings
and its BOM. The response is a sparse map of `N~TEXT` rows; every written line counts as seen, so it can be edited
right away. A JSON, YAML or TOML file that was sound, or is new, is checked as an edit's is.

## nibash

A bash interpreter ([mvdan/sh](https://github.com/mvdan/sh)). Every call starts afresh in the project directory: `cd`,
variables and functions do not carry over, and calls run in parallel. Jobs and named directories do carry over.
Programs run as real processes with empty stdin, `PAGER=cat`, `GIT_PAGER=cat`, `TERM=dumb` and
`GIT_TERMINAL_PROMPT=0`. A command still running at `timeout` (default 2 minutes, at most 10) is not stopped; it goes on
as a job.

`cat`, `head`, `tail`, `grep`, `egrep`, `fgrep`, `rg`, `sed`, `cut` and `wc` run as nib's own when their output reaches
the model; they print `[PATH#TAG]` blocks of anchored rows. They take nearly every option agents give them, and work on
a file's bytes as GNU's do: a carriage return, a byte order mark, a NUL and a last line without its line break count for
what they are. A form nib's own lacks runs the system program, with a note, as does one of them piped into a real
program or redirected to a file. `type cat` names the system program.

- **sed** is nib's own for scripts of `s`, `y`, `d`, `p`, `q`, `Q`, `=`, `a`, `i`, `c` and blocks, with every kind of
  address, with and without `-n` and `-E`. Lines it only selects stay rows to edit from; lines it changes print as text.
  `N`, `h`, labels and patterns RE2 cannot run exactly as sed would run the system sed.
- **sed -i** (Linux and Windows) is nib's own for the same scripts, on UTF-8 text files up to 8 MiB. The call lists each
  file with its new tag and the changed rows to edit from, also one the agent never read, and names the files left as
  they were, as a pattern that matches nothing leaves them. `-i.bak`, links, files with several names and other files go
  to the system sed.
- **grep** takes `-P` where RE2 reads the pattern as Perl does, else the system grep runs it, and `-f`, `-a` and `-I`.
- **cut** takes `-c`, `-b` and `-f` with `-d`, `-s`, `--complement` and `--output-delimiter`.

- **git.** Where its output reaches the model, `status`, `diff`, `show`, `log`, `ls-files` and the subcommands that
  change a repository run the real git and are reformatted: paths grouped by folder, `--stat` with exact counts, diffs
  as anchored rows, commit headers on one line (abbreviated hash, author email unless it is yours, local time to the
  minute), and hints, progress lines and what ssh says of its own connection (a refused X11 forwarding, a host added to
  `known_hosts`) hidden. The full output stays in the log. A rebase, merge or pull that joins
  incoming commits with the branch's own ends with a note naming the files both sides changed (or none), and one that
  cannot fast-forward with how the branches diverged.
- **find and ls** print paths grouped by folder. `ls -l` prints what most of its rows share once, above them, and on a
  row only what differs:

  ```
  [size time name; unless shown: files -rw-r--r--, folders drwxr-xr-x, owner me:me, date Dec 22]
  55412 16:42 bold.woff2
  -rw------- 497842 16:39 private.png
  312 Oct 19 10:15 notes.md
  400 18:16 refs/
  ```

  A file's link count prints only where it is not 1 (`2 links`), a folder's never, nor a symlink's `lrwxrwxrwx`. A
  short listing the header would not shorten stays as it is, and a real program, a file and the log get `ls`'s own
  lines.
- **ps** says which program each process is: rows lose their padding and a Java program its JVM options (shown as `…`),
  since a line cut to a width otherwise ends before the class. Processes that look the same name the folder they work in
  (Linux only), and what looks like a password or token prints as `[redacted]`:

  ```
  PID PPID %CPU RSS COMMAND
  1140346 2222 104 3866424 java … org.gradle.launcher.daemon.bootstrap.GradleDaemon 9.8.0  (in ~/shop/api)
  1325946 2222 52.9 1881208 java … org.gradle.launcher.daemon.bootstrap.GradleDaemon 9.8.0  (in ~/shop/web)
  1786504 1785982 66.3 509244 node ~/shop/tools/dev.js build
  ```

  `grep` still searches `ps`'s own lines, and an option it matched prints; `cut -c1-N` takes its width from the short
  line. A real program, a file and the log get `ps`'s own lines.
- **busy** (Linux only) shows what uses the machine now, by the folder processes work in: a repository, or a folder that
  uses a good part of the machine. `busy DIR` lists the processes working at or below `DIR`, with their PIDs:

  ```
  load 29.82 32.75 31.81 on 16 cores, 92% busy now; 18G of 61G memory available; up 2h51m
  CPU% (100 is a core) MEM PROCESSES FOLDER: MAIN PROGRAMS
  527 4.6G 24 ~/game: blender, python3 capture.py ×2
  219 5.2G 6 ~/shop/api: java GradleDaemon ×2, node dev.js
  43 6.9G 178 rest of ~: firefox, plasmashell
  ```

  It watches for half a second; memory is what a process holds of its own, without what it shares.
- **git-each ARGS** runs `git ARGS` in every repository below the current directory, each repository's output under a
  `==> NAME <==` header, or as `NAME: LINE` when it is one plain line, so `git-each status -sb` gives a clean
  repository's branch and how far it is ahead or behind on one line, and `git-each log --oneline --branches --not
  --remotes` the commits that are on no remote. `{base}` is the repository's `base` in `nib.json`, else the upstream of
  its branch when that tracks a branch of another name, else `origin/HEAD`. In a folder its repository does not track
  (a workspace that ignores its lanes of worktrees) the repositories are found by walking the folder, worktrees
  included; with none found it says so and fails. `git-each --pending ARGS` runs git only in the repositories with
  changed or untracked files, a branch ahead of or behind its upstream, or no upstream; `git-each --pending` alone is
  their `status -sb`, so one short call lists what is unlanded.
- **git worktree add** on a filesystem whose files can share their data on disk (btrfs, XFS, bcachefs, OCFS2; Linux only)
  clones the files from the worktree it runs in rather than writing them again. git checks each clone and writes what
  that worktree has otherwise. The result and what it prints are git's. git does it all alone in the sandbox, with a
  sparse checkout, `core.autocrlf` or `core.eol=crlf`, a `post-checkout` or `post-index-change` hook, or words nib does
  not know, and always writes files of 4 KB and less, those whose attributes have it convert them (`filter`, as LFS's,
  `ident`, `eol`), and repositories whose larger files hold under 1 MB. Where files are many and small it takes two to
  three times as long as git, as git reads the clones back. A script or another program that runs git gets git's own;
  `nib worktree add ARGS` gives it nib's.
- **Deletes go to the trash.** `rm`, `unlink`, `git rm`, `git clean`, `find -delete`, `find -exec rm`, `xargs rm` and
  `edit`'s `REM` move files to the user's trash; a system `rm` run another way (`bash -c`, `sudo`) deletes, and the call
  says so. `trash list` shows them, `trash restore [-f] PATH` puts one back. What a memory filesystem holds
  (tmpfs, ramfs; Linux only) is deleted instead, since a trash there would keep the memory in use, and the call says so.
  So is what lies in a folder `nib.json` calls [disposable](#disposable-folders), such as a build's.
- **A failed `cd`** (or `pushd`, `popd`) ends the call unless the command line handles it (`if`, `&&`, `||`), as under
  `set -e`.
- **`cd --keep DIR`** changes into `DIR` and keeps the agent there: its later nibash calls start in `DIR`, and relative
  paths in `read`, `grep`, `find`, `edit` and `write` mean it, for that agent and the subagents it starts from then on
  (each is told on its first call), across a restart of nib too. A builder working in another checkout than the
  project's sends it once and can no longer write to the main checkout by a short path. Keeping the directory it works in
  without a pin, the project's or its Claude Code worktree, takes it away; the rest of that call prints paths as later
  calls read them. `~name/` paths mean what they did. After the agent's context is compacted or cleared, its next call
  tells it of the pin again. When `DIR` is gone the pin goes with it: the agent is told where calls start instead, and
  its first call that would run or write something is refused, once, unless its own call deleted `DIR` and told it.
- **Jobs.** `background: true` or `cmd &` start a job, wherever the `&` stands; `jobs`, `wait`, `kill` and `disown` work
  on them as bash's do, and `$!` and `jobs -p` give a job spec (`%3`). A job is a shell of its own, which knows the jobs
  it started. A job's output goes to its log, and while its call runs also into the call's output, so `cmd & wait` shows
  it as bash would, and into a pipe or file its statement printed to; a call ends naming the log of each job it started
  that still runs. Inside `$(...)` a job prints to its log only. Finished jobs are reported at the next call. The end of
  nib, by its client's going, SIGTERM, SIGINT or SIGHUP, ends the calls and jobs that run; a disowned job's program runs
  past it and goes on printing to its log. A log that is full at 64 MiB keeps the output's last lines too, under a line
  saying how much it leaves out.
- **Memory.** On Linux with systemd, the programs of a call and of the jobs it starts may hold 2 GB together, and no
  swap. A call that needs more is stopped, every program of it at once, and says so; `memory: "8G"` gives a call more.
  Files a program only reads or writes do not count, as the kernel gives their memory back first. When the whole machine
  runs out, what nibash started goes before your other programs. A server a call leaves running keeps to that call's
  limit; one that must go on whatever happens belongs in a unit of its own (`systemd-run --user`).
- **Disk writes.** On Linux nib counts what a call's programs, and the children they wait for, write to disk. A call or
  job that wrote 1 GB or more says so to the agent, with what the session wrote in the last 24 hours, and past 100 GB
  (`NIB_WRITES`) nib raises an alert for you, which `nib doctor` lists for every session that runs. Files in memory do
  not count, a program counts once it ends, and a daemon it leaves behind never does. One that syncs a btrfs filesystem
  is also charged for what others had waiting there.
- **An overloaded machine.** On Linux and macOS an agent whose call ends while hardly anything gets done any more is told
  so, and to start nothing heavy until it is over; on Linux also in which folder and by which programs the most is used.
  That takes a load of 6 times the processors and programs that wait half of the time (on macOS, a load that is still
  that high in the last 5 seconds, or memory pressure the system calls critical); a machine that is only busy, as with a
  few builds at once, brings no word. An agent hears it once in 5 minutes. A call that runs when it happens does not
  keep the agent waiting until its timeout: within 15 seconds it returns with the word and goes on as a job, at most
  once in half an hour. nib limits nothing here; on Linux `busy` shows more.
- **Timers.** Where Claude Code was started with nib's channel, the `timer` tool sends the main agent a message later:
  `every: 50` each 50 minutes whatever happens, `idle: 5` only once the session has been idle for 5 minutes, and again
  after each further idle stretch, so `idle: 50` keeps the prompt cache warm without interrupting work; `once` sends
  only the first, `cancel` takes a timer's id, and a call without arguments lists them. The session is idle while no
  nib call runs and the main agent's turn has ended, since the last sign of work: a nib call, a message of the user's,
  any tool call's end, any agent's. A turn whose end no hook told (one the user interrupted) counts as running for 30
  more minutes. Timers are the main agent's only, as a channel message lands in the main conversation: the tool is not
  offered without the channel, and a subagent's call of it is refused. They end with the session's nib server.
- **`kill`** is bash's: signal names and numbers, `-l`, job specs such as `%+`, `%-` and `%?text`, and bash's messages.
  The shell it would signal is the call: `kill $$` ends the call, `kill 0` ends it and what it started, as their traps
  allow. `kill -1`, the client nib serves, nib's relay and the client's process group are refused, so a kill cannot end
  the session.
- **`trap`** is bash's, signal traps included, which run when a kill sends their signal to the shell; `trap ''` signals
  stay ignored in the programs the shell starts, and a subshell runs the `EXIT` trap it set. A command
  with a `DEBUG` or `RETURN` trap, or with `coproc`, which nibash lacks, is refused before any of it runs.
- **Changed files** are listed with their new tags after the command; small changes to files the agent saw print as
  rows.
- **Failures** that the exit status hides (stderr sent to `/dev/null`, an earlier pipeline stage) are named in a closing
  line. A failed command whose stderr went to `/dev/null` has its first line quoted there, as in
  `[exit 2, its stderr discarded: "cat: x: No such file or directory"]`; the output itself stays without it.
- **`PIPESTATUS`** holds the exit status of each stage of the last pipeline, as in bash. **`time`** counts the
  processor time of the programs under it, prints to standard error and follows `TIMEFORMAT` and `-p`; nib's own
  commands run inside nib, so a note names those it left out.
- `hash -d name=dir` defines a named directory; bare `hash -d` lists them. A pipeline's last stage runs in the shell, so
  `... | read v` sets `v`.

### Long output

Output over 400 rows or 30 KiB is cut and saved whole to a log in `$XDG_RUNTIME_DIR/nib/` (or the temp directory). A
decider picks the rows that stay; rows of a cut are numbered `N|TEXT` by log line, so `read LOG:A-B plain:true` shows
a gap.

A program that prints without end cannot fill nib's memory: past 16 MiB or 200,000 lines nib holds only the first and
last 256 KiB, which it shows without asking a decider or a summarizer. The log goes on to its 64 MiB limit.

| Decider | Keeps |
| --- | --- |
| `keywords` (default) | the first 30 and last 100 rows, plus rows naming errors or failures with 3 rows around each |
| `fixed` | the first 100 and last 200 rows |
| `openrouter` | keyword hits plus windows a decision model rates as relevant to the call's `description` and `expect` |

With `NIB_DECIDER_SUMMARY`, output over 150 lines or 12 KB is summarized instead: a `<summary>` of up to 3 sentences,
then the log lines it points at, and for a failed call its last 20 lines. A call asking for help (`--help`, a bare `help`
subcommand, `man`, `info`) is never summarized: its reference text stays whole within the budget, and past it gets the
decider's lines. Summarizers are OpenRouter model ids,
`claude-p:MODEL` (runs `claude -p` with no tools) or `opencode:PROVIDER/MODEL` (runs OpenCode 2 with an isolated data
folder). `/nibash summaries off` or `nibash_status`'s `summaries` turns them off for a session. With `openrouter`, and
with an OpenRouter model as summarizer, output and commands are sent to OpenRouter with zero data retention requested,
so a model no provider serves that way is refused and the next one answers. An OpenRouter summarizer takes
`@reasoning=LEVEL` and `@max=DOLLARS`, the most a host may charge for a million input tokens: dozens of hosts sell a
model at up to ten times the lowest price, and OpenRouter spreads requests over them. Name the model again without a
limit after it, as in `vendor/m@max=0.05,vendor/m`, for when no host is that cheap.

Files named `*.log` or `*.out`, or in an untracked `log`, `logs` or `test-logs` folder, print as plain output when read
through nibash, so they are cut and summarized too.

`nib shape --log PATH --purpose TEXT [--exit N] [--command TEXT]` prints what nibash would show of a saved log, for
build and test wrappers.

#### Through a gateway

`nib setup --gateway https://HOST/v1` sends every decision, rule check and OpenRouter summary to a gateway that speaks
OpenRouter's wire, such as Thoth: `POST /systemone` and `POST /chat/completions` below that address. Models then go by
the gateway's names, and the gateway has its own key, in `~/.config/nib/gateway-key` or `NIB_DECIDER_KEY`; an OpenRouter
key is never sent to it:

```sh
nib setup --gateway https://HOST/v1 --decider openrouter:openrouter/typesafe/jev-1.14 \
  --summary openrouter/deepseek/deepseek-v4.1-flash-1017@max=0.05,claude-p:haiku
```

Each request asks the gateway not to keep its text (`x-thoth-no-store`), as it holds program output, and the ledger
counts the cost the gateway states (`x-thoth-cost`). A spent limit (a 429 that asks for a wait of a minute or more)
rests the model for up to ten minutes, as a refused key does.

Every decision, rule verdict and summary is appended as one JSON line to `~/.local/state/nib/models.jsonl`: the call,
the models asked and the one that answered, why others failed, requests, cached answers, input tokens, cost and time,
the command and its description, and what came of it (windows picked, each rule's score and the ones that refused it,
the summary's ranges). It holds no program output. `nib stats [--since 7d|12h|DATE] [--limit N]` counts it by call and
model and lists the latest refusals and close calls; `jq` reads the rest. Past 8 MiB the ledger becomes `models.jsonl.1`,
replacing the one before, and a new one begins; `nib stats` and `nib doctor` read both.

The command, description, `expect` and failures a line quotes have what looks like a secret replaced by `[redacted]`,
and a command is cut after 4,000 characters. Taken for a secret are:

- a value of 8 characters or more given to a name that ends in `key`, `token`, `secret`, `password`, `passwd`,
  `passphrase` or `credentials`, as `NAME=value`, `name: value` or `--name value`, but for a `$VARIABLE`;
- what follows `Bearer` or `Basic`, the password in a URL, and a PEM private key;
- a token told by how it begins: `sk-`, `rk_`, `pk_`, `ghp_` and its kin, `github_pat_`, `glpat-`, `xoxb-`, `AKIA`,
  `ASIA`, `AIza`, `ya29.`, `npm_`, `hf_`, `pypi-`, or a JSON web token;
- a run of 32 or more letters and digits in both cases with at least 4 digits. A hash or a UUID stays, and so does a
  secret of any other form.

Every form nib's own commands hand to a real program is counted in `~/.local/state/nib/fallbacks.jsonl`: an option or
pattern feature `grep`, `sed`, `cut` and the others lack, a `printf` form left to bash, by its reason (`option -P`,
`a backreference \1`, `%(...)T`, `a float outside the C numeric locale`) and its shape, with every operand and option
value as `...` and the words of a `sed` script too, so it holds no data. A call writes one line per form with its count.
`nib stats fallbacks [--since 7d] [--limit N] [--host HOST]...` lists the reasons by count, what nib lacks first, then
what follows the locale or the machine, then errors bash or the program reports; each `--host` adds that machine's log,
read over ssh by its own nib.

Every call nib's own tools refuse is logged in `~/.local/state/nib/refusals.jsonl`, once the same agent's next call of
that tool tells how it went on: the tool, the reason, the call's shape, whether the next call was served or refused, what
it changed (a patch's `files`, `tags`, `lines` or `text`, or the arguments' names) and nib's other tools called between.
It holds no data either: a reason keeps only the words nib's own messages are made of, as in
`Line ... does not exist in ... (file has ... lines)`, and a shape the arguments' names, the kind of each path's selector
and a patch's operations, as in `input[[path#TAG], PUT N.=N]`. A path that fails beside others that are served is no
refusal. `nib stats tools [--since 7d] [--limit N] [--host HOST]...` lists the reasons by tool and count, each with how
the agents went on and its commonest shapes.

### Command rules

A `nib.json` can forbid commands:

```json
{"rules": [
  {"program": ["gradlew", "gradle"], "why": "Gradle runs through zenit-dev's MCP tools"},
  {"program": "zenit-dev", "args": "^(build|test)( |$)", "why": "use zd_build / zd_test"},
  {"rule": "Do not run full test suites directly.", "match": "gradle|test", "why": "Use the zenit-dev MCP tools."},
  {"rule": "Do not pipe or filter zenit-dev's output.", "program": "zenit-dev", "piped": true}
]}
```

nibash checks every command a call may run, including inside pipelines, `$(...)`, wrappers like `env` and `xargs`, and
`bash -c` strings. `program` rules match by base name, `args` is a regex over the arguments, and `"piped": true` narrows
a rule to a program whose output, errors included, goes into a pipe, `<(...)` or `>(...)`. nib decides these itself; a
`rule` text beside `piped` is only what the agent is told. Any other `rule` is judged by the decision model, with the
programs the call runs, when `match` hits the command text and, if it names a `program` (and `args`), only when the call
runs it, so name programs where you can: a word such as `test` is in many a path. The same command in the same folder is
asked once a session. Without a model these are skipped. A refused call runs nothing and exits 126. The nearest
`nib.json` with rules at or above the call's directory applies.

`{"unlimited": ["zenit-dev"]}` names programs, by base name, that nibash starts without its memory limit and does not
mark as the first to go, for one that watches over its own memory. The nearest `nib.json` with `unlimited` applies, and
hides no rules above it.

### Disposable folders

A `nib.json` can name folders whose content a program makes again, so that deleting it does not fill the trash. The disk
is free at once, unless a snapshot of the filesystem (Timeshift, Snapper) still holds the files:

```json
{"disposable": ["build", "zig-out", "site/dist"]}
```

A bare name stands for every folder of that name below the file, a path for that one folder. nibash's deleting commands
then delete there for good; `edit`'s `REM` still uses the trash. As a wrong `rm` cannot be taken back, the file's word is
not enough. What is deleted goes to the trash all the same, and the call says why, when:

- git tracks a file in the folder, or does not ignore it (a source package may be named `build` too);
- it is in a git repository or worktree inside the folder, or holds one.

The nearest `nib.json` with `disposable` at or above what is deleted applies, and hides no rules above it.

## Named directories

nib shortens long paths with names: `~orm/workflow/Repo.java`. Names work in every tool and, unquoted, in nibash;
programs receive the real path. They come from:

- `nib.json` in the server's directory: `{"directories": {"orm": "path/to/orm"}}`.
- JVM source roots (`src/<set>/java`, `src/<set>/kotlin`) with a package prefix of 24 characters or more, unless
  `"autoDirectories": false`. nib searches for them at startup, the nearest folders first, for at most a second.
- `hash -d name=dir` in nibash, for that agent and the subagents it starts afterwards.
- Directories an agent keeps seeing, which nib names itself and announces in a note. Names used in two sessions are kept
  in `~/.local/state/nib/names/` for later ones. `NIB_AUTO_NAMES=0` turns this off.
- An agent's names of both kinds survive a restart of nib (kept in `~/.local/state/nib/agents/`), so its paths keep
  printing under them and it is not told of them again, unless its context was compacted or cleared since.

Names start with a lowercase letter and can contain lowercase letters, digits, underscores and dashes:
`hash -d claude_fix=/path/to/project` defines `~claude_fix/` exactly as written.

## Agents and seen lines

nib tracks what each agent has seen, per file version, to decide which lines an edit may anchor on. Claude Code
subagents are told apart by nib's hook, OpenCode sessions by their session id; a fork starts with a copy of what its
parent had seen. When an agent's context is compacted or cleared, what it saw before stops counting. What agents saw is
kept across restarts in `~/.local/state/nib/seen/` as hashes and line numbers, never text.

The hook also refuses the built-in `Read` for files nib can read, naming the equivalent nib call with the file's absolute
path; sending the same call again lets it through.

## When nib is killed

What a client starts as `nib` is a small relay (2 MB of memory of its own), which runs the server as a process below it
and passes the messages between the two. When the server dies, killed by a system out of memory or by a crash, the relay
starts another within a second and the session goes on: nothing to reconnect, nothing to configure.

- A call the dead server was running gets an error, as it may have done part of its work. The error tells the agent that
  nib works again and to go on: to send a call that only reads again at once, and any other after checking what it did.
  Calls sent while no server runs wait for the next one.
- What agents saw, their tags and named directories are kept. Jobs and timers are lost, and programs the dead server
  started may run on. The main agent is told so at its next call, and you by a toast of the nibash mod.
- The next server is the nib installed by then, so ending a session's server (its pid is `$$` in nibash) updates it.
- A server that refuses its settings as the session starts ends nib with its message, as before. Later, the relay gives
  up after eight servers in a row that never answered.

## A folder's instructions

Claude Code reads the `CLAUDE.md` of the project folder and of those above it at the start, and that of a folder below it
once its own tools read or edit a file there. nib replaces those tools, so it adds them itself, after the answer of the
first call that touches a file in or below the folder:

```
[This project's instructions for folders this call touched, added once. Follow them in all work there as you do ...]

[src/ui/CLAUDE.md] 203 lines, plain: the project's instructions for src/ui/
...
```

- The line before them and nib's server instructions tell the agent to follow them there as it does the project's own,
  and to check against them what it already changed, as an edit lands before its answer adds them.
- `read`, `edit` and `write` add the instructions of every folder between the project folder and their files, the
  outermost first; a refused edit does too. `grep`, nibash's own commands (`cat`, `head`, `sed`, `grep`, `sed -i`, a file
  written from a here-document) and hosted tools do so for a folder all the files they show are in, and otherwise only
  name the files, once. A search that lists paths or counts adds nothing.
- Each agent gets them once: a subagent of its own, a fork only what its parent was not shown, and all of them again
  after a compaction or `/clear` (where nib's hook tells of it) or once the file changed. Instructions an agent read or
  wrote itself are not added.
- One answer adds at most 24 KiB, and only what leaves the answer short enough for Claude Code to show it whole. A file
  that does not fit is named with its size, never cut; if it fits alone, the next call there adds it.
- Which files count is as in Claude Code: `CLAUDE.md`, `.claude/CLAUDE.md` and `CLAUDE.local.md`, and `AGENTS.md` in a
  folder without them when neither the project folder nor one above it has them. Files they import with `@path` follow
  them, up to four levels deep, unless they lie outside the project.
- What `claudeMdExcludes` excludes in Claude Code's settings is neither added nor named, nor is what it imports. nib reads
  the setting from the user's, the project's, the local and the managed settings files, at each call, so a change holds
  at once. It does not see one given with `--settings`, by a server or by device management.
- `.claude/rules/` and the setting Project instructions (whether Claude Code reads `AGENTS.md`) are not read.

## Sandboxing

- `NIB_CONFIRM_OUTSIDE_ROOTS=1`: writes outside the client's MCP roots ask the user through elicitation, and are refused
  without it. Reads are not restricted.
- `NIB_SANDBOX=1`: every tool, reads included, stays inside the roots, judged after resolving symlinks. nibash's
  programs run in bwrap with the system read-only, the roots writable, a private `/tmp` and no network
  (`NIB_SANDBOX_NETWORK=1` allows it). Without bwrap nib refuses to start unless `NIB_SHELL=0`. A decision model or a
  summarizer, `claude-p` and `opencode` too, sends output out of the sandbox, so nib starts with one only when
  `NIB_DECIDER_SANDBOX=1` allows it.

## Providers

`nib --provider NAME=PROGRAM` runs `PROGRAM nib-provider`, an MCP server on stdio, and offers its tools as `NAME_TOOL`
(zemble's `search` becomes `zemble_search`). A provider answers with prose and locations, which nib prints as anchored
rows of the file as it is now. The protocol is in `docs/design-providers.md`.

## The nibash mod

`mods/nibash` is a Claude Code mod, installed by `nib setup --user`. It shows running nibash calls and jobs in a band
above the prompt and a toast when a job ends. A toast also tells you, once, of what is wrong with nib itself and would
otherwise reach only the agent: a model OpenRouter refuses (a spent key), a hosted provider that did not start, or a
hook that never reported; and of a session whose programs wrote over 100 GB to the disk in a day, again at each
doubling, naming the programs that wrote most. Its slash commands open panes: `/nibash` (commands and their output, and
those alerts), `/trash` (with restore buttons), `/tokens` (characters returned per agent and tool), `/names` and
`/seen`.

`/copy-reply` copies what the assistant answered since your last message, and unlike `/copy` it does not wait for the
turn to end. Run again, it copies only what came after the last copy, made by itself or by `/copy`, or, when nothing
did, everything since your message once more; `/copy-reply all` copies all of that at any time. Each run leaves a line in
the conversation at once, which says what was copied and which the model never reads. It leaves out the remarks made
between tool calls, and that line says how many: a text of one paragraph with a tool call after it in the same turn, or,
while the turn runs, with none yet. What closes a turn is always copied, and so is a text of several paragraphs, a list
or a table, as that is a report. Every message copied is parted from the next by a line `---`. `/copy-reply last` copies
the newest answer alone, from before your last message if there is none since. A message you send while the assistant
works counts as your last one too.

## Environment variables

| Variable | Default | Meaning |
| --- | --- | --- |
| `NIB_DIRECTORY` | working directory | the project directory |
| `NIB_SHELL` | on | `0` turns nibash off |
| `NIB_MEMORY` | `2G` | what the programs of one nibash call may hold together (Linux with systemd); `off` sets no limit |
| `NIB_WRITES` | `100G` | what a session's programs may write to disk in a day before nib raises an alert (Linux); `off` counts nothing |
| `NIB_SANDBOX` | unset | `1` confines every tool to the roots |
| `NIB_SANDBOX_NETWORK` | unset | `1` gives sandboxed programs the network |
| `NIB_SANDBOX_BIND` | unset | directories (`:` separated) bound read-only in the sandbox |
| `NIB_PROVIDERS_SANDBOX` | unset | `1` allows providers under `NIB_SANDBOX=1` |
| `NIB_CONFIRM_OUTSIDE_ROOTS` | unset | `1` asks before writes outside the roots |
| `NIB_AUTO_NAMES` | on | `0` turns off automatic named directories |
| `NIB_CHANNEL` | unset | `1` when Claude Code was started with nib's channel, so job ends wake the agent |
| `NIB_DECIDER` | `keywords` | `fixed`, `keywords` or `openrouter` |
| `NIB_DECIDER_KEY` | `$OPENROUTER_API_KEY` | OpenRouter key; else `~/.config/nib/openrouter-key`, then OpenCode's login |
| `NIB_DECIDER_MODEL` | `typesafe/jev-1.14` | decision models, comma separated, in order of preference |
| `NIB_DECIDER_URL` | `https://openrouter.ai/api/alpha/decisions` | decision endpoint |
| `NIB_DECIDER_GATEWAY` | unset | base URL of a gateway asked in OpenRouter's place; its key is `NIB_DECIDER_KEY`, else `~/.config/nib/gateway-key` |
| `NIB_DECIDER_TIMEOUT` | `30000` | milliseconds per decision |
| `NIB_DECIDER_SUMMARY` | unset | summarizers, comma separated, in order of preference |
| `NIB_DECIDER_SUMMARY_URL` | `https://openrouter.ai/api/v1/chat/completions` | chat endpoint |
| `NIB_DECIDER_SUMMARY_TIMEOUT` | `30000` | milliseconds per summary |
| `NIB_DECIDER_OPENCODE` | `opencode` | the OpenCode 2 binary |
| `NIB_DECIDER_CACHE` | unset | directory to cache decisions and summaries on disk |
| `NIB_DECIDER_LEDGER` | `~/.local/state/nib/models.jsonl` | the ledger of model calls `nib stats` reads; `off` keeps none |
| `NIB_FALLBACK_LOG` | `~/.local/state/nib/fallbacks.jsonl` | the log of fallbacks `nib stats fallbacks` reads; `off` keeps none |
| `NIB_REFUSAL_LOG` | `~/.local/state/nib/refusals.jsonl` | the log of refused calls `nib stats tools` reads; `off` keeps none |
| `NIB_DECIDER_SANDBOX` | unset | `1` allows `openrouter` and every summarizer under `NIB_SANDBOX=1` |

nib keeps its files under the home folder on every OS (`XDG_*` variables move them): settings in `~/.config/nib`,
state in `~/.local/state/nib`, the mod in `~/.local/share/nib`.

## Platforms

- On macOS the trash is `~/.Trash`; on Windows nib uses a freedesktop-layout trash in `~/.local/share/Trash`.
- On Windows, programs run in a job object; `kill` supports `HUP`, `INT`, `QUIT`, `KILL`, `TERM` and signal 0. nibash
  runs programs from `PATH` (e.g. Git for Windows), and process substitution is not available.
- Sandbox mode needs bwrap, so it works on Linux only.

## Development

```sh
go test ./...     # Go unit tests
bun install
bun test          # black-box suites against the binary over MCP
bun typecheck     # go vet and tsgo --noEmit
gofmt -l .
```

`bun bench/run.ts` compares a harness's built-in tools with nib on real editing tasks through Claude Code and OpenCode.
It makes paid model calls; `--plan`, `--validate`, `--reparse`, `--recheck` and `--report` do not. Results are stored
in `bench/results/` and reused.

See `AGENTS.md` for the source layout, `docs/` for design notes.
