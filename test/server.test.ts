import { afterEach, describe, expect, test } from "bun:test"
import { Client } from "@modelcontextprotocol/sdk/client/index.js"
import { StdioClientTransport } from "@modelcontextprotocol/sdk/client/stdio.js"
import { ElicitRequestSchema, ListRootsRequestSchema } from "@modelcontextprotocol/sdk/types.js"
import { mkdir, mkdtemp, readFile, realpath, rm, writeFile } from "node:fs/promises"
import { tmpdir } from "node:os"
import path from "node:path"
import { pathToFileURL } from "node:url"
import { binary } from "./support/engine"
import { skimName } from "./support/tools"

const directories: string[] = []
afterEach(async () => { await Promise.all(directories.splice(0).map((directory) => rm(directory, { recursive: true, force: true }))) })

async function workspace() {
  const directory = await realpath(await mkdtemp(path.join(tmpdir(), "nib-server-")))
  directories.push(directory)
  return directory
}

type Options = { confirm?: boolean; roots?: string[]; elicit?: (message: string) => { action: "accept" | "decline"; content?: Record<string, string> }; env?: Record<string, string> }

async function connect(directory: string, options: Options = {}) {
  const capabilities = { ...options.roots && { roots: { listChanged: true } }, ...options.elicit && { elicitation: { form: {} } } }
  const client = new Client({ name: "test", version: "1" }, { capabilities })
  if (options.roots) client.setRequestHandler(ListRootsRequestSchema, async () => ({ roots: options.roots!.map((root) => ({ uri: pathToFileURL(root).href })) }))
  const prompts: string[] = []
  if (options.elicit) client.setRequestHandler(ElicitRequestSchema, async (request) => {
    prompts.push(request.params.message)
    return options.elicit!(request.params.message)
  })
  // Claude Code's config folder is one of the workspace's own, so the user's settings change no test.
  await client.connect(new StdioClientTransport({
    command: await binary(),
    cwd: directory,
    env: { PATH: process.env.PATH ?? "", HOME: process.env.HOME ?? "", XDG_STATE_HOME: process.env.XDG_STATE_HOME ?? "", XDG_DATA_HOME: process.env.XDG_DATA_HOME ?? "", XDG_CONFIG_HOME: process.env.XDG_CONFIG_HOME ?? "", CLAUDE_CONFIG_DIR: path.join(directory, "claude-config"), NIB_SHELL: "0", ...options.confirm && { NIB_CONFIRM_OUTSIDE_ROOTS: "1" }, ...options.env },
    stderr: "pipe",
  }))
  clients.push(client)
  const call = async (name: string, args: Record<string, unknown>) => {
    const result = await client.callTool({ name, arguments: args }) as { isError?: boolean; content: { type: string; text?: string; data?: string; mimeType?: string }[] }
    return { ...result, text: result.content[0]?.text ?? "" }
  }
  return { client, call, prompts }
}

const clients: Client[] = []
afterEach(async () => { await Promise.all(clients.splice(0).map((client) => client.close().catch(() => undefined))) })

const tagOf = (text: string) => /#([0-9A-F]{4})\]/.exec(text)![1]!

describe("MCP server", () => {
  test("lists five always-loaded tools within Claude Code's description limit", async () => {
    const { client } = await connect(await workspace())
    const { tools } = await client.listTools()
    expect(tools.map((tool) => tool.name).sort()).toEqual(["edit", "find", "grep", "read", "write"])
    for (const tool of tools) {
      expect(tool._meta).toEqual({ "anthropic/alwaysLoad": true })
      expect(tool.description!.length).toBeLessThanOrEqual(2048)
    }
    for (const name of ["read", "grep", "find"]) expect(tools.find((tool) => tool.name === name)!.annotations?.readOnlyHint).toBe(true)
    const edit = tools.find((tool) => tool.name === "edit")!.description!
    expect(edit).not.toContain("*** Begin Patch")
    expect(edit).not.toContain("*** End Patch")
    expect(client.getInstructions()!.length).toBeLessThanOrEqual(2048)
  })

  test("tool definitions and instructions stay within a size budget", async () => {
    const { client } = await connect(await workspace())
    const { tools } = await client.listTools()
    const size = tools.reduce((sum, tool) => sum + tool.description!.length + JSON.stringify(tool.inputSchema).length, 0) + client.getInstructions()!.length
    // Every session carries these in each model call's context; 8.2K characters is about 2K tokens.
    expect(size).toBeLessThanOrEqual(8200)
  })

  test("with nibash, eight tools: the shell's description and the whole set stay within their budgets", async () => {
    const { client } = await connect(await workspace(), { env: { NIB_SHELL: "1" } })
    const { tools } = await client.listTools()
    const skim = skimName(tools as never)
    expect(tools.map((tool) => tool.name).sort()).toEqual(["edit", "find", "grep", "nibash", "nibash_status", "read", skim, "write"].sort())
    const nibash = tools.find((tool) => tool.name === "nibash")!
    expect(nibash.description!.length).toBeLessThanOrEqual(2048)
    const readLog = tools.find((tool) => tool.name === skim)!
    expect(readLog.annotations?.readOnlyHint).toBe(true)
    expect(readLog.description!.length).toBeLessThanOrEqual(2048)
    expect(nibash.description).toStartWith("Run a command in nibash, nib's shell")
    expect(client.getInstructions()).toContain("so do nibash's own commands when their output comes to you")
    const size = tools.reduce((sum, tool) => sum + tool.description!.length + JSON.stringify(tool.inputSchema).length, 0) + client.getInstructions()!.length
    // The shell adds about 1.8K characters to the five file tools, its status tool included, that tool's four arguments for the mod's
    // panes another 0.3K, and the skim tool 720; write's append and read's heading selector cost 0.1K, and cd --keep and the trash's
    // exception in the shell's description another 0.1K, and the one job difference left (a job in $(...)) 40; busy and what ps leaves
    // out 0.1K, and the line that has an agent follow a folder's CLAUDE.md 0.1K; the cap leaves little room to grow, and every character
    // costs every session.
    expect(size).toBeLessThanOrEqual(11640)
  })

  test("nibash's file views anchor edits through MCP, and its program output is plain", async () => {
    const directory = await workspace()
    await writeFile(path.join(directory, "a.txt"), "one\ntwo needle\nthree\n")
    const { call } = await connect(directory, { env: { NIB_SHELL: "1" } })
    const found = await call("nibash", { command: "grep -n needle a.txt | head -5", description: "find the needle" })
    expect(found.text).toBe(`[a.txt#${tagOf(found.text)}]\n*2:two needle`)
    const edited = await call("edit", { input: `[a.txt#${tagOf(found.text)}]\nPUT 2:\n+two NEEDLE` })
    expect(edited.isError).toBeFalsy()
    expect(await readFile(path.join(directory, "a.txt"), "utf8")).toBe("one\ntwo NEEDLE\nthree\n")
    expect((await call("nibash", { command: "printf 'x\\n' | tr x y; exit 3" })).text).toBe("y\n[exit 3]")
    expect((await call("nibash", { command: "if then" })).text).toStartWith("nibash: ")
  })

  test("the first call that touches a folder adds its CLAUDE.md after the answer, whichever tool it is", async () => {
    const files = { "CLAUDE.md": "general rules\n", "ui/CLAUDE.md": "ui rules, see @style.md\n", "ui/style.md": "style\n", "ui/a.txt": "one needle\n" }
    const added = "[This project's instructions for folders this call touched, added once. Follow them in all work there as you do the project's own CLAUDE.md, and check what you already changed there against them.]\n\n[ui/CLAUDE.md] 1 line, plain: the project's instructions for ui/\nui rules, see @style.md\n\n[ui/style.md] 1 line, plain: imported by ui/CLAUDE.md\nstyle"
    const calls: [string, Record<string, unknown>][] = [
      ["read", { paths: ["ui/a.txt"] }],
      ["grep", { pattern: "needle" }],
      ["write", { path: "ui/new.txt", content: "x\n" }],
      ["edit", { input: "[ui/a.txt]\nPUT >$:\n+two" }],
      ["nibash", { command: "cat ui/a.txt" }],
    ]
    for (const [tool, args] of calls) {
      const directory = await workspace()
      await mkdir(path.join(directory, "ui"))
      for (const [name, content] of Object.entries(files)) await writeFile(path.join(directory, name), content)
      const { call } = await connect(directory, { env: { NIB_SHELL: "1" } })
      const first = await call(tool, args)
      expect(first.isError).toBeFalsy()
      expect(first.text).toEndWith(`\n\n${added}`)
      expect(first.text).not.toContain("general rules")
      expect((await call("read", { paths: ["ui/a.txt"], full: true })).text).not.toContain("ui rules")
    }
  })

  test("a folder's CLAUDE.md that Claude Code's settings exclude is not added, from whichever settings file and from the moment it says so", async () => {
    for (const settings of ["claude-config/settings.json", ".claude/settings.json", ".claude/settings.local.json"]) {
      const directory = await workspace()
      for (const folder of ["ui", "mux", path.dirname(settings)]) await mkdir(path.join(directory, folder))
      for (const folder of ["ui", "mux"]) {
        await writeFile(path.join(directory, folder, "CLAUDE.md"), `${folder} rules\n`)
        await writeFile(path.join(directory, folder, "a.txt"), "one\n")
      }
      const exclude = (globs: string[]) => writeFile(path.join(directory, settings), JSON.stringify({ claudeMdExcludes: globs }))
      await exclude(["**/ui/CLAUDE.md"])
      const { call } = await connect(directory)
      const both = await call("read", { paths: ["ui/a.txt", "mux/a.txt"] })
      expect(both.text).toContain("mux rules")
      expect(both.text).not.toContain("ui/CLAUDE.md")
      await exclude([])
      expect((await call("read", { paths: ["ui/a.txt"], full: true })).text).toContain("ui rules")
    }
  })

  test("nibash's git diff rows anchor edits through MCP with no read", async () => {
    const directory = await workspace()
    await writeFile(path.join(directory, "a.go"), "package a\n\nfunc A() {}\n")
    const env = { GIT_CONFIG_GLOBAL: "/dev/null", GIT_CONFIG_SYSTEM: "/dev/null", GIT_AUTHOR_NAME: "t", GIT_AUTHOR_EMAIL: "t@t", GIT_COMMITTER_NAME: "t", GIT_COMMITTER_EMAIL: "t@t" }
    const { call } = await connect(directory, { env: { NIB_SHELL: "1", ...env } })
    expect((await call("nibash", { command: "git init -q -b main && git add -A && git commit -qm first" })).text).toBe("(no output)")
    await writeFile(path.join(directory, "a.go"), "package a\n\nfunc A() { return }\n")
    const diff = await call("nibash", { command: "git diff" })
    const tag = tagOf(diff.text)
    expect(diff.text).toBe(`[a.go#${tag}]\n@@ -1,3 +1,3 @@\n 1:package a\n 2:\n-|func A() {}\n+3:func A() { return }`)
    const edited = await call("edit", { input: `[a.go#${tag}]\nPUT 3:\n+func A() { return 1 }` })
    expect(edited.isError).toBeFalsy()
    expect(await readFile(path.join(directory, "a.go"), "utf8")).toBe("package a\n\nfunc A() { return 1 }\n")
  })

  test("with nib's hook, rows an agent holds print as row-map rows, past 30 lines as one marker, until its context is compacted", async () => {
    const directory = await workspace()
    const runtime = await workspace()
    await writeFile(path.join(directory, "a.txt"), Array.from({ length: 120 }, (_, i) => `line ${i + 1}`).join("\n") + "\n")
    const env = { XDG_RUNTIME_DIR: runtime }
    const hook = async (input: Record<string, unknown>) => {
      const run = Bun.spawn([await binary(), "hook"], { stdin: new Blob([JSON.stringify({ session_id: "6d0b5e1c", ...input })]), stdout: "pipe", env: { ...process.env, ...env } })
      expect(await new Response(run.stdout).text()).toBe("")
      expect(await run.exited).toBe(0)
    }
    const { client } = await connect(directory, { env })
    let uses = 0
    const call = async (name: string, args: Record<string, unknown>) => {
      const id = `toolu_${++uses}`
      await hook({ hook_event_name: "PreToolUse", tool_name: `mcp__nib__${name}`, tool_input: {}, tool_use_id: id })
      const result = await client.callTool({ name, arguments: args, _meta: { "claudecode/toolUseId": id } }) as { content: { text: string }[] }
      return result.content[0]!.text
    }
    const read = (selector: string) => call("read", { paths: [`a.txt:${selector}`] })
    await hook({ hook_event_name: "SessionStart", source: "startup" })
    await read("1-5")
    const short = await read("1-6")
    expect(short).toContain("\n1~line 1\n2~line 2\n3~line 3\n4~line 4\n5~line 5\n6:line 6\n")
    expect(short).not.toContain("[lines")
    await read("10-109")
    expect(await read("10-110")).toContain("\n[lines 10-109 unchanged since you saw them]\n110:line 110\n")
    // Rows an edit moved print under their current numbers, and an edit anchors on one with a ~ check.
    const inserted = await call("edit", { input: `[a.txt#${tagOf(short)}]\nPUT <1:\n+line 0` })
    // Line 2 the edit's own response showed; the rest moved under it.
    expect(await read("2-7")).toContain("\n2:line 1\n3~line 2\n4~line 3\n5~line 4\n6~line 5\n7~line 6\n")
    const anchored = await call("edit", { input: `[a.txt#${tagOf(inserted)}]\nPUT 3:\n~line 2\n+line two` })
    expect(anchored).not.toContain("refused")
    expect((await readFile(path.join(directory, "a.txt"), "utf8")).split("\n").slice(0, 4)).toEqual(["line 0", "line 1", "line two", "line 3"])
    await hook({ hook_event_name: "PostCompact", trigger: "manual", compact_summary: "the summary" })
    const after = await read("1-7")
    expect(after).toContain("\n1:line 0\n")
    expect(after).not.toContain("[lines")
    expect(after).not.toContain("~line")
  })

  test("a message the user sends after a /clear is told the named directories it uses that the agent had", async () => {
    const directory = await workspace()
    const runtime = await workspace()
    const widgets = path.join(directory, "modules/server/src/main/java/be/example/widgets")
    await mkdir(widgets, { recursive: true })
    // The server keeps the session id it started with; after a /clear, hooks see a new one, and Claude Code's process id.
    const { call } = await connect(directory, { env: { XDG_RUNTIME_DIR: runtime, NIB_SHELL: "1", CLAUDE_CODE_SESSION_ID: "6d0b5e1c" } })
    const hook = async (session: string, input: Record<string, unknown>) => {
      const env = { ...process.env, XDG_RUNTIME_DIR: runtime, CLAUDE_CODE_SESSION_ID: session, CLAUDE_PID: String(process.pid) }
      const run = Bun.spawn([await binary(), "hook"], { stdin: new Blob([JSON.stringify({ session_id: session, ...input })]), stdout: "pipe", env })
      expect(await run.exited).toBe(0)
      return await new Response(run.stdout).text()
    }
    await call("nibash", { command: `hash -d w=${widgets}` })
    const message = { hook_event_name: "UserPromptSubmit", prompt: "go on in ~w/Repo.java" }
    expect(await hook("6d0b5e1c", message)).toBe("")
    await hook("7e1f0a2b", { hook_event_name: "SessionStart", source: "clear" })
    const told = JSON.parse(await hook("7e1f0a2b", message)) as { hookSpecificOutput: { hookEventName: string; additionalContext: string } }
    expect(told.hookSpecificOutput).toEqual({
      hookEventName: "UserPromptSubmit",
      additionalContext: "nib's named directories in this message, which work in every nib tool and in nibash:\n~w = modules/server/src/main/java/be/example/widgets",
    })
    expect(await hook("7e1f0a2b", message)).toBe("")
    expect((await call("nibash", { command: "test -d ~w && echo resolves" })).text).toBe("resolves")
  })

  test("named directories from nib.json are announced, resolve in every tool and print in short form", async () => {
    const directory = await workspace()
    const deep = path.join(directory, "modules/server/src/main/java/be/example/server/orm")
    await mkdir(deep, { recursive: true })
    await writeFile(path.join(deep, "Repo.java"), "class Repo {}\n")
    await writeFile(path.join(directory, "nib.json"), JSON.stringify({ directories: { orm: "modules/server/src/main/java/be/example/server/orm" }, autoDirectories: false }))
    const { client, call } = await connect(directory, { env: { NIB_SHELL: "1" } })
    expect(client.getInstructions()).toEndWith("\n~orm = modules/server/src/main/java/be/example/server/orm\nName a directory you will use again with hash -d name=dir in nibash: ~name/ then works in every tool, for you and the subagents you start.")
    expect((await call("read", { paths: ["~orm/Repo.java"] })).text).toStartWith("[~orm/Repo.java#")
    expect((await call("nibash", { command: "cat ~orm/Repo.java" })).text).toStartWith("[~orm/Repo.java#")
    expect((await call("nibash", { command: "ls ~orm; echo '~orm'; env | grep -c 'HOME orm' || true" })).text).toBe("Repo.java\n~orm\n0")
  })

  test("read, edit and write round-trip; failures are tool errors, not protocol errors", async () => {
    const directory = await workspace()
    await writeFile(path.join(directory, "a.txt"), "one\ntwo\n")
    await writeFile(path.join(directory, "pixel.png"), Buffer.from([137, 80, 78, 71, 13, 10, 26, 10]))
    const { call } = await connect(directory)
    const read = await call("read", { paths: ["a.txt", "pixel.png"] })
    expect(read.content[1]).toEqual({ type: "image", data: Buffer.from([137, 80, 78, 71, 13, 10, 26, 10]).toString("base64"), mimeType: "image/png" })
    const edited = await call("edit", { input: `[a.txt#${tagOf(read.text)}]\nPUT 2.=2:\n+TWO` })
    expect(edited.isError).toBeFalsy()
    expect(await readFile(path.join(directory, "a.txt"), "utf8")).toBe("one\nTWO\n")
    const stale = await call("edit", { input: `[a.txt#${tagOf(read.text)}]\nPUT 1.=1:\n+x\nPUT 2.=2:\n+y` })
    expect(stale.isError).toBe(true)
    expect(stale.text).toContain("is stale")
    expect((await call("write", { path: "b.txt", content: "bee\n" })).text).toStartWith("Created [b.txt#")
    expect((await call("grep", { pattern: "bee" })).text).toContain("*1:bee")
  })

  test("new options travel through MCP: grep modes and reapply tokens", async () => {
    const directory = await workspace()
    await writeFile(path.join(directory, "a.txt"), Array.from({ length: 30 }, (_, index) => `row ${index + 1}`).join("\n") + "\n")
    const { call } = await connect(directory)
    expect((await call("grep", { pattern: "row 1", mode: "count", glob: ["*.txt"] })).text).toBe("11 matches in 1 files\n\n11 a.txt")
    expect((await call("grep", { pattern: "row", paths: ["a.txt:5-6"], before: 0, after: 0 })).text).toContain("*5:row 5\n*6:row 6")
    expect((await call("read", { paths: ["a.txt:1-2"], plain: true })).text).toBe("[a.txt] lines 1-2 of 30, plain\nrow 1\nrow 2")
    const read = await call("read", { paths: ["a.txt:1-2"] })
    const refused = await call("edit", { input: `[a.txt#${tagOf(read.text)}]\nPUT 20.=20:\n+TWENTY` })
    expect(refused.isError).toBe(true)
    const applied = await call("edit", { input: `REAPPLY ${/REAPPLY ([a-z0-9]{6})$/.exec(refused.text)![1]}` })
    expect(applied.isError).toBeFalsy()
    expect(applied.text).toContain("19:row 19\n[line 20 as you sent it]\n21:row 21")
  })

  test("arguments in other tools' shapes work and teach nib's own: filePath with offset and limit, one path string, numbers as strings", async () => {
    const directory = await workspace()
    await writeFile(path.join(directory, "a.txt"), "one\ntwo\nthree\nfour\n")
    const { call } = await connect(directory)
    const borrowed = await call("read", { filePath: "a.txt", offset: "2", limit: "2" })
    expect(borrowed.text).toMatch(/^\[read takes paths, like \["a\.txt:2\+2"\]; filePath, offset, limit were read that way\]\n\n\[a\.txt#[0-9A-F]{4}\]\n2:two\n3:three\n/)
    expect((await call("read", { paths: "a.txt:4" })).text).toMatch(/^\[a\.txt#[0-9A-F]{4}\]\n4:four\n/)
    const missing = await call("read", { maxLineLength: 10 })
    expect([missing.isError, missing.text]).toEqual([true, 'read needs paths, a list like ["src/a.ts", "src/b.ts:120-180"]'])
    const grep = await call("grep", { pattern: "two", path: "a.txt", before: "0", after: "30" })
    expect(grep.text).toStartWith('[grep takes paths, a list like ["a.txt"]; path was read that way]\n\n1 matches in 1 files')
    expect(grep.text).toContain("*2:two\n 3:three\n 4:four")
    expect(grep.text).toEndWith("[after 30 is over its limit of 20, so 20 was used]")
    expect((await call("find", { paths: "a.txt" })).text).toStartWith("1 file\n\na.txt (4 lines")
  })

  test("JSON mistakes are read as meant, with a note: lists sent as JSON text, and a patch sent as one line of escapes", async () => {
    const directory = await workspace()
    await writeFile(path.join(directory, "a.txt"), "one\ntwo\n")
    const { call } = await connect(directory)
    const listed = (value: string) => `[paths was a string holding a JSON list; it was read as the list ${value}, so send the list itself]`
    const read = await call("read", { paths: '["a.txt"]' })
    expect(read.text).toStartWith(`${listed('["a.txt"]')}\n\n[a.txt#`)
    const grep = await call("grep", { pattern: "two", paths: '["a.txt"]', glob: '["*.txt"]' })
    expect(grep.text).toStartWith(`${listed('["a.txt"]')}\n[glob was a string holding a JSON list; it was read as the list ["*.txt"], so send the list itself]\n\n1 matches in 1 files`)
    expect((await call("find", { paths: '["a.txt"]' })).text).toStartWith(`${listed('["a.txt"]')}\n\n1 file`)
    const edited = await call("edit", { input: `[a.txt#${tagOf(read.text)}]\\nPUT 2:\\n+TWO` })
    expect(edited.isError).toBeFalsy()
    expect(edited.text).toStartWith("[the patch came as one line with escaped line breaks (\\n); it was read with real line breaks, so send those]\n\n[a.txt#")
    expect(await readFile(path.join(directory, "a.txt"), "utf8")).toBe("one\nTWO\n")
    // A failed call keeps the note, so the model learns both things at once.
    const missing = await call("grep", { pattern: "x", paths: '["nope.txt"]' })
    expect([missing.isError, missing.text]).toEqual([true, `${listed('["nope.txt"]')}\n\nnope.txt does not exist`])
    // The end of a tool call's markup after the list, as small models leave it, is dropped; other text after it leaves one path.
    const marked = await call("grep", { pattern: "one", paths: '["a.txt"]><parameter name="mode' })
    expect(marked.text).toStartWith(`[paths was a string holding a JSON list; it was read as the list ["a.txt"], and the tool-call markup after it ("><parameter name=\\"mode") was dropped, so send the list itself]\n\n1 matches in 1 files`)
    expect((await call("read", { paths: '["a.txt"]>' })).text).toStartWith('[paths was a string holding a JSON list; it was read as the list ["a.txt"], and the tool-call markup after it (">") was dropped, so send the list itself]\n\n[a.txt#')
    expect((await call("read", { paths: '["a.txt"]x' })).text).toBe('["a.txt"]x does not exist')
    // Text that only looks like a list stays one path, and a one-line patch without escapes is left to the parser.
    expect((await call("read", { paths: "[draft].txt" })).text).toBe("[draft].txt does not exist")
    expect((await call("edit", { input: "PUT 1:" })).text).not.toContain("escaped line breaks")
    // Globs written as one string with commas between them are read as the list they spell; braces keep their own commas.
    await writeFile(path.join(directory, "b.md"), "two\n")
    const globbed = await call("grep", { pattern: "(?i)two", glob: "*.txt, {b,c}.md" })
    expect(globbed.text).toStartWith('[glob "*.txt, {b,c}.md" was read as the list ["*.txt","{b,c}.md"]; a comma in a name matches as [,]]\n\n2 matches in 2 files')
    expect((await call("find", { glob: "{a,b}.*" })).text).not.toContain("was read as the list")
  })

  test("grep takes another grep tool's names for its modes, with a note", async () => {
    const directory = await workspace()
    await writeFile(path.join(directory, "a.txt"), "one\ntwo\n")
    const { call } = await connect(directory)
    expect((await call("grep", { pattern: "two", mode: "content" })).text).toStartWith("[mode content was read as matches, nib's name for it]\n\n1 matches in 1 files\n\n[a.txt#")
    expect((await call("grep", { pattern: "two", mode: "files_with_matches" })).text).toBe("[mode files_with_matches was read as files, nib's name for it]\n\n1 matches in 1 files\n\na.txt")
    const wrong = await call("grep", { pattern: "two", mode: "lines" })
    expect([wrong.isError, wrong.text]).toEqual([true, 'mode "lines" is not one of matches, files or count'])
  })

  test("find, read info, read since, grep replace and CP travel through MCP", async () => {
    const directory = await workspace()
    await writeFile(path.join(directory, "a.txt"), "one\ntwo\nthree\n")
    const { call } = await connect(directory)
    expect((await call("find", { glob: "*.txt" })).text).toMatch(/^1 file\n\na\.txt \(3 lines, 14 bytes, \d+s ago\)$/)
    const info = await call("read", { paths: ["a.txt"], info: true })
    expect(info.text).toMatch(/^\[a\.txt#[0-9A-F]{4}\] 3 lines, 14 bytes, about 4 tokens; longest line 5 chars \(line 3\); LF; modified \d+s ago$/)
    const preview = await call("grep", { pattern: "t(\\w+)", replace: "T$1" })
    expect(preview.text).toContain("]\n>2|Two\n>3|Three\n")
    const applied = await call("edit", { input: `REAPPLY ${/REAPPLY ([a-z0-9]{6})$/.exec(preview.text)![1]}` })
    expect(applied.isError).toBeFalsy()
    expect(await readFile(path.join(directory, "a.txt"), "utf8")).toBe("one\nTwo\nThree\n")
    const since = await call("read", { paths: [`a.txt#${tagOf(info.text)}`] })
    expect(since.text).toBe(`[a.txt#${tagOf(applied.text)}] changed since #${tagOf(info.text)}: 2 lines added, 2 removed\n 1:one\n-|two\n-|three\n+2:Two\n+3:Three`)
    const copied = await call("edit", { input: `[a.txt#${tagOf(applied.text)}]\nCP b.txt` })
    expect(copied.text).toStartWith(`Copied a.txt to [b.txt#${tagOf(applied.text)}]`)
    expect(await readFile(path.join(directory, "b.txt"), "utf8")).toBe("one\nTwo\nThree\n")
  })

  test("by default, writes outside the roots proceed without asking", async () => {
    const directory = await workspace()
    const outside = await workspace()
    const { call, prompts } = await connect(directory, { roots: [directory], elicit: () => ({ action: "decline" }) })
    expect((await call("write", { path: path.join(outside, "a.txt"), content: "a" })).isError).toBeFalsy()
    expect(await readFile(path.join(outside, "a.txt"), "utf8")).toBe("a")
    expect(prompts).toEqual([])
  })

  test("client roots widen where writes may go without asking", async () => {
    const directory = await workspace()
    const extra = await workspace()
    const { call, prompts } = await connect(directory, { confirm: true, roots: [directory, extra], elicit: () => ({ action: "decline" }) })
    expect((await call("write", { path: path.join(extra, "x.txt"), content: "x" })).isError).toBeFalsy()
    expect(prompts).toEqual([])
  })

  test("writes outside the roots ask the user; directory approval lasts for the session", async () => {
    const directory = await workspace()
    const outside = await workspace()
    let answer: "decline" | "once" | "directory" = "decline"
    const { call, prompts } = await connect(directory, {
      confirm: true,
      roots: [directory],
      elicit: (message) => answer === "decline" ? { action: "decline" } : { action: "accept", content: { scope: answer === "once" ? "this file once" : `everything under ${outside} this session` } },
    })
    const denied = await call("write", { path: path.join(outside, "a.txt"), content: "a" })
    expect(denied.isError).toBe(true)
    expect(denied.text).toContain("declined")
    expect(prompts[0]).toBe(`nib wants to create ${path.join(outside, "a.txt")}, which is outside the workspace. Allow it?`)
    answer = "once"
    expect((await call("write", { path: path.join(outside, "a.txt"), content: "a" })).isError).toBeFalsy()
    expect((await call("write", { path: path.join(outside, "b.txt"), content: "b" })).isError).toBeFalsy()
    expect(prompts).toHaveLength(3)
    answer = "directory"
    await call("write", { path: path.join(outside, "c.txt"), content: "c" })
    answer = "decline"
    expect((await call("write", { path: path.join(outside, "d.txt"), content: "d" })).isError).toBeFalsy()
    expect(prompts).toHaveLength(4)
  })

  test("without elicitation support, writes outside the workspace are refused", async () => {
    const directory = await workspace()
    const outside = await workspace()
    const { call } = await connect(directory, { confirm: true })
    const result = await call("write", { path: path.join(outside, "a.txt"), content: "a" })
    expect(result.isError).toBe(true)
    expect(result.text).toContain("outside the workspace roots")
  })

  test("the stdio entrypoint serves the tools", async () => {
    const directory = await workspace()
    await writeFile(path.join(directory, "a.txt"), "hello\n")
    const client = new Client({ name: "test", version: "1" })
    await client.connect(new StdioClientTransport({ command: await binary(), cwd: directory, stderr: "pipe" }))
    try {
      const result = await client.callTool({ name: "read", arguments: { paths: ["a.txt"] } }) as { content: { text: string }[] }
      expect(result.content[0]!.text).toMatch(/^\[a\.txt#[0-9A-F]{4}\]\n1:hello$/)
    } finally { await client.close() }
  })

  test("NIB_CONFIRM_OUTSIDE_ROOTS=1 turns on confirmation for writes outside the roots", async () => {
    const directory = await workspace()
    const outside = await workspace()
    const writeOutside = async (env: Record<string, string>) => {
      const client = new Client({ name: "test", version: "1" })
      await client.connect(new StdioClientTransport({ command: await binary(), cwd: directory, env, stderr: "pipe" }))
      try {
        return await client.callTool({ name: "write", arguments: { path: path.join(outside, "a.txt"), content: "a" } }) as { isError?: boolean; content: { text: string }[] }
      } finally { await client.close() }
    }
    const env = { PATH: process.env.PATH ?? "", XDG_STATE_HOME: process.env.XDG_STATE_HOME ?? "", XDG_DATA_HOME: process.env.XDG_DATA_HOME ?? "", XDG_CONFIG_HOME: process.env.XDG_CONFIG_HOME ?? "" }
    const confirmed = await writeOutside({ ...env, NIB_CONFIRM_OUTSIDE_ROOTS: "1" })
    expect(confirmed.isError).toBe(true)
    expect(confirmed.content[0]!.text).toContain("outside the workspace roots")
    expect((await writeOutside(env)).isError).toBeFalsy()
  })

  test("NIB_SANDBOX=1 keeps every tool inside the roots", async () => {
    const directory = await workspace()
    const outside = await workspace()
    await writeFile(path.join(outside, "secret.txt"), "secret answer\n")
    const readOutside = async (env: Record<string, string>) => {
      const client = new Client({ name: "test", version: "1" })
      await client.connect(new StdioClientTransport({ command: await binary(), cwd: directory, env, stderr: "pipe" }))
      try {
        return await client.callTool({ name: "read", arguments: { paths: [path.join(outside, "secret.txt")] } }) as { isError?: boolean; content: { text: string }[] }
      } finally { await client.close() }
    }
    const env = { PATH: process.env.PATH ?? "", XDG_STATE_HOME: process.env.XDG_STATE_HOME ?? "", XDG_DATA_HOME: process.env.XDG_DATA_HOME ?? "", XDG_CONFIG_HOME: process.env.XDG_CONFIG_HOME ?? "" }
    const boxed = await readOutside({ ...env, NIB_SANDBOX: "1" })
    expect(boxed.isError).toBe(true)
    expect(boxed.content[0]!.text).toBe(`${path.join(outside, "secret.txt")} is outside the sandbox, which allows only ${directory}`)
    expect((await readOutside(env)).content[0]!.text).toContain("secret answer")
  })
})

test("find's limit budgets output and skip explicitly pages individual files", async () => {
  const directory = await workspace()
  await Promise.all(Array.from({ length: 205 }, (_, i) => writeFile(path.join(directory, `f${String(i).padStart(3, "0")}.txt`), "x\n")))
  const { client, call } = await connect(directory)
  const { tools } = await client.listTools()
  const schema = tools.find((tool) => tool.name === "find")!.inputSchema.properties!
  expect(JSON.stringify(schema.skip)).toContain("Omit for a compact overview")
  expect(schema.expect).toBeUndefined()
  const first = await call("find", { limit: "20" })
  expect(first.isError).toBeFalsy()
  expect(first.text).toStartWith("205 files\n\n")
  expect(first.text.split("\n\n")[1]!.split("\n")).toHaveLength(20)
  expect(first.text).toEndWith("[205 files; continue with skip 20]")
  const next = await call("find", { limit: 20, skip: 20 })
  expect(next.text).toContain("f020.txt")
  expect(next.text).not.toContain("f019.txt")
  const oversized = await call("find", { limit: 999 })
  expect(oversized.isError).toBeFalsy()
  expect(oversized.text).toContain("limit 999 is over its limit of 200, so 200 was used")
})
