import { describe, expect, mock, test } from 'claude-code/testing'

import { count, elapsed, parse, parseNames, parseRestored, parseSeen, parseTokens, parseTrash, replies, rows, said, sinceTyped, structuredText } from '../hooks/register'

const go = { agent: 'main', command: 'go test ./...', description: 'Run all Go tests', started: 1_000, tail: ['ok  internal/engine'] }
const bench = { id: 1, agent: 'agent:a1', command: 'bun bench/run.ts', started: 0, running: true, log: '/run/nib/job-1.log', tail: ['run 1 of 3', 'run 2 of 3'] }

describe('reading nibash_status', () => {
  test('a duration is m:ss, or h:mm:ss from an hour on', () => {
    expect(elapsed(42_000)).toBe('0:42')
    expect(elapsed(3_723_000)).toBe('1:02:03')
    expect(elapsed(-5)).toBe('0:00')
  })

  test('Claude Code passes structured content on as the JSON of one text block', () => {
    expect(structuredText([{ type: 'text', text: '{"commands":[],"jobs":[]}' }])).toEqual({ commands: [], jobs: [] })
    expect(structuredText([{ type: 'text', text: 'Nothing running.' }])).toBeUndefined()
    expect(structuredText([])).toBeUndefined()
  })

  test('only nib answer shapes are read', () => {
    expect(parse({ commands: [go], jobs: [bench] }, 43_000)).toEqual({ commands: [go], jobs: [bench], at: 43_000 })
    expect(parse(undefined, 0)).toBeUndefined()
    expect(parse({ commands: [{ ...go, started: 'soon' }], jobs: [] }, 0)).toBeUndefined()
    expect(parse({ commands: [], jobs: [{ ...bench, running: 'yes' }] }, 0)).toBeUndefined()
    const alerts = [{ id: 'model:x', text: 'Key limit exceeded' }]
    expect(parse({ commands: [], jobs: [], alerts }, 0)).toEqual({ commands: [], jobs: [], alerts, at: 0 })
    expect(parse({ commands: [], jobs: [], alerts: [{ id: 'model:x' }] }, 0)).toBeUndefined()
  })

  test('the band leaves out ended jobs past a window; the pane keeps them', () => {
    const status = { commands: [go], jobs: [bench, { ...bench, id: 2, running: false, exit: 1, ended: 30_000 }], at: 43_000 }
    expect(rows(status, false).map(row => [row.label, row.time, row.title, row.command, row.agent])).toEqual([
      ['nibash', '0:42', 'Run all Go tests', 'go test ./...', undefined],
      ['job %1', '0:43', 'bun bench/run.ts', undefined, 'subagent'],
    ])
    expect(rows(status, true).at(-1)?.time).toBe('exit 1 after 0:30')
    expect(rows(status, 14_000)).toHaveLength(3)
    expect(rows(status, 13_000)).toHaveLength(2)
  })

  test('a job carrying on a call the mod saw is titled by its description, its command beneath', () => {
    const described = new Map([[said('bun  bench/run.ts'), 'Benchmark three runs']])
    expect(rows({ commands: [], jobs: [bench], at: 43_000 }, false, [], described).map(row => [row.title, row.command])).toEqual([['Benchmark three runs', 'bun bench/run.ts']])
    // A lone cmd & is the job nib prints as "cmd &", however the call spaced it.
    expect(said('sleep 5&')).toBe(said('sleep  5 &'))
    expect(rows({ commands: [], jobs: [bench], at: 43_000 }, false).map(row => [row.title, row.command])).toEqual([['bun bench/run.ts', undefined]])
  })

  test('a call still in its request is left out once, as the transcript shows it', () => {
    const status = { commands: [go, { ...go, started: 2_000 }], jobs: [], at: 43_000 }
    expect(rows(status, false, ['go test ./...']).map(row => row.time)).toEqual(['0:41'])
    expect(rows(status, false, ['go vet ./...'])).toHaveLength(2)
  })

  test('a model call is labelled by its kind: a rules check, a summary, a shaped log, else the decider', () => {
    const models = ['rules', 'summary', 'shape', 'decider'].map(kind => ({ kind, model: 'm', started: 40_000 }))
    expect(rows({ commands: [], jobs: [], models, at: 43_000 }, false).map(row => row.label)).toEqual(['rules', 'summary', 'shape', 'decider'])
  })
})

for (const surface of ['terminal', 'desktop'] as const) {
  test(`a nibash call shows as a card while it runs, and a job that ends turns green, gets a toast and goes (${surface})`, async ($, on) => {
    const clock = mock.clock(on, { now: 43_000 })
    let answer: unknown = { commands: [go], jobs: [bench] }
    const asked: unknown[] = []
    on('mcp.call', async (_, e) => {
      asked.push(e)
      // As Claude Code passes it on: the structured content's JSON as the one text block.
      return { value: { content: [{ type: 'text', text: JSON.stringify(answer) }], isError: false } }
    })
    const toasts: string[] = []
    on('ui.toast', async (_, e) => {
      toasts.push(e.text)
      return { value: undefined }
    })
    let release = () => {}
    on('tool.call', { tool: 'mcp__nib__nibash' }, async () => {
      await new Promise<void>(resolve => (release = resolve))
      return { result: 'done' }
    })
    // The engine's own band, which the mod's gives way to once nothing runs.
    on('ui.render', { component: 'AbovePrompt' }, ($, e) => {
      const { Box } = $.ui.resolve(e)
      return <Box key="engine" />
    })
    const call = $.tool.call({ tool: 'mcp__nib__nibash', command: 'go test ./...' })
    await clock.settle()
    expect(asked.at(-1)).toEqual({ server: 'nib', tool: 'nibash_status', args: { tail: 12, json: true } })
    const band = await $.ui.mount({
      plugin: 'nibash',
      surface,
      component: 'AbovePrompt',
      props: { hasSurvey: false, isWorking: true, maxRows: 12, bodyColumns: 100 } as never,
    })
    // The call in its request shows in the transcript, so the band leaves it out until the request ends.
    expect(await band.find({ text: /Run all Go tests/ })).toBeUndefined()
    expect((await band.find({ key: 'j1:agent:a1' }))?.text).toBe('job %1 0:43 bun bench/run.ts subagentrun 2 of 3')
    release()
    await call
    await clock.advance(1_000)
    const card = await band.find({ key: 'c0:main:1000' })
    expect(card?.text).toBe('nibash 0:43 Run all Go testsgo test ./...ok  internal/engine')
    expect(card?.props).toMatchObject({ borderStyle: 'round', borderColor: 'suggestion', width: 49 })
    // Two cards side by side on a band 100 wide, and the hint beneath.
    expect((await band.find({ key: 'line:0' }))?.children).toHaveLength(2)
    expect(await band.find({ text: '/nibash shows the full output' })).toBeDefined()
    // The job ends: the next look toasts it once, and its card turns green until ENDED_MS has passed.
    answer = { commands: [], jobs: [{ ...bench, running: false, exit: 0, ended: 45_000 }] }
    await clock.advance(1_000)
    expect(toasts).toEqual(['nibash job %1 ended, exit 0: bun bench/run.ts'])
    expect((await band.find({ key: 'j1:agent:a1' }))?.props).toMatchObject({ borderColor: 'success' })
    expect((await band.find({ key: 'j1:agent:a1' }))?.text).toContain('job %1 exit 0 after 0:45')
    await clock.advance(11_000)
    expect(await band.find({ text: /bun bench/ })).toBeUndefined()
    // Nothing runs and nothing just ended, so nib is asked no more.
    const count = asked.length
    await clock.advance(5_000)
    expect(asked.length).toBe(count)
  })
}

test('a narrow band stacks its cards, a failed job is red, and cards past the cap are counted', async ($, on) => {
  const clock = mock.clock(on, { now: 43_000 })
  const failed = { ...bench, id: 2, command: 'npm run lint', running: false, exit: 2, ended: 42_000 }
  const jobs = [bench, failed, { ...bench, id: 3 }, { ...bench, id: 4 }]
  on('mcp.call', async () => ({ value: { content: [], isError: false, structuredContent: { commands: [], jobs } } }))
  on('tool.call', { tool: 'mcp__nib__nibash' }, async () => ({ result: 'done' }))
  on('ui.render', { component: 'AbovePrompt' }, ($, e) => {
    const { Box } = $.ui.resolve(e)
    return <Box key="engine" />
  })
  // The call the failed job carries on, as the mod sees it: its description titles the job's card.
  await $.tool.call({ tool: 'mcp__nib__nibash', command: 'npm run lint', description: 'Lint the tree' } as never)
  await clock.settle()
  const band = await $.ui.mount({ plugin: 'nibash', surface: 'terminal', component: 'AbovePrompt', props: { hasSurvey: false, isWorking: true, maxRows: 20, bodyColumns: 60 } as never })
  // 60 columns hold one card of at least 34 across: they stack, three at most, and the fourth is counted.
  for (const line of ['line:0', 'line:1', 'line:2']) expect((await band.find({ key: line }))?.children).toHaveLength(1)
  expect(await band.find({ key: 'line:3' })).toBeUndefined()
  expect((await band.find({ key: 'j2:agent:a1' }))?.props).toMatchObject({ borderColor: 'error', width: 60 })
  expect((await band.find({ key: 'j2:agent:a1' }))?.text).toContain('Lint the tree')
  expect(await band.find({ text: '+1 more in /nibash' })).toBeDefined()
  // A band with room for one row of cards shows only that row.
  await band.redraw({ hasSurvey: false, isWorking: true, maxRows: 6, bodyColumns: 60 } as never)
  expect(await band.find({ key: 'line:1' })).toBeUndefined()
  expect(await band.find({ text: '+3 more in /nibash' })).toBeDefined()
})

test('the pane shows each command and job with its last output lines', async ($, on) => {
  const clock = mock.clock(on, { now: 43_000 })
  on('mcp.call', async () => ({ value: { content: [], isError: false, structuredContent: { commands: [go], jobs: [bench] } } }))
  on('tool.call', { tool: 'mcp__nib__nibash' }, async () => ({ result: 'done' }))
  await $.tool.call({ tool: 'mcp__nib__nibash', command: 'go test ./...' })
  await clock.settle()
  const pane = await $.ui.mount({ plugin: 'nibash', surface: 'terminal', component: 'Pane', requestId: 'nibash', props: { title: 'nibash', isFocused: false } as never })
  for (const line of ['ok  internal/engine', 'run 1 of 3', 'run 2 of 3']) {
    expect(await pane.find({ text: new RegExp(line) })).toBeDefined()
  }
})

test('an alert is toasted once, stays in the pane while nib gives it, and toasts again only after it was gone', async ($, on) => {
  const clock = mock.clock(on, { now: 43_000 })
  const refused = { id: 'model:limit', text: 'Key limit exceeded since 14:05' }
  let alerts = [refused]
  on('mcp.call', async () => ({ value: { content: [], isError: false, structuredContent: { commands: [], jobs: [], alerts } } }))
  const toasts: string[] = []
  on('ui.toast', async (_, e) => { toasts.push(e.text); return { value: undefined } })
  on('tool.call', { tool: 'mcp__nib__nibash' }, async () => ({ result: 'done' }))
  const call = async () => {
    await $.tool.call({ tool: 'mcp__nib__nibash', command: 'go test ./...' })
    await clock.settle()
  }
  await call()
  await call()
  expect(toasts).toEqual([`nib: ${refused.text} (nib doctor checks more)`])
  const pane = await $.ui.mount({ plugin: 'nibash', surface: 'terminal', component: 'Pane', requestId: 'nibash', props: { title: 'nibash', isFocused: false } as never })
  expect(await pane.find({ text: /Key limit exceeded/ })).toBeDefined()
  alerts = []
  await call()
  expect(await pane.find({ text: /Key limit exceeded/ })).toBeUndefined()
  alerts = [refused]
  await call()
  expect(toasts).toHaveLength(2)
})

test('/nibash opens the pane and a second /nibash closes it again', async ($, on) => {
  on('mcp.call', async () => ({ value: { content: [], isError: false, structuredContent: { commands: [], jobs: [] } } }))
  let up = false
  on('ui.panes', async () => ({ value: up ? [{ id: 'nibash', title: 'nibash', isShown: true, isFocused: true, isPlaced: true }] : [] }))
  on('ui.open', async () => { up = true; return { value: { isPlaced: true } } })
  on('ui.close', async () => { up = false; return { value: undefined } })
  await $.command.run({ command: 'nibash' })
  expect(up).toBe(true)
  await $.command.run({ command: 'nibash' })
  expect(up).toBe(false)
})

describe('the trash pane', () => {
  const gone = { path: '/work/gone.txt', shown: 'gone.txt', when: 1_000 }

  test('nib answers are read in nib shape only', () => {
    expect(parseTrash({ trash: { entries: [gone, { ...gone, dir: true }] } })).toEqual([{ ...gone, dir: undefined }, { ...gone, dir: true }])
    expect(parseTrash({ trash: { entries: [] } })).toEqual([])
    expect(parseTrash({ trash: { entries: [{ ...gone, when: 'noon' }] } })).toBeUndefined()
    expect(parseTrash({ commands: [], jobs: [] })).toBeUndefined()
    expect(parseRestored({ restore: { path: '/a', done: true, message: 'restored a' } })).toEqual({ done: true, message: 'restored a' })
    expect(parseRestored({ restore: { done: 'yes', message: 'x' } })).toBeUndefined()
  })

  test('/trash lists what nib trashed, and a button puts one back through nib', async ($, on) => {
    mock.clock(on, { now: 43_000 })
    const calls: Record<string, unknown>[] = []
    let listed = [gone, { ...gone, path: '/work/old', shown: 'old', dir: true }]
    on('mcp.call', async (_, e) => {
      const args = e.args
      calls.push(args)
      if (typeof args.restore === 'string') {
        listed = listed.filter(entry => entry.path !== args.restore)
        return { value: { content: [], isError: false, structuredContent: { commands: [], jobs: [], restore: { path: args.restore, done: true, message: 'restored gone.txt' }, trash: { entries: listed } } } }
      }
      return { value: { content: [], isError: false, structuredContent: { commands: [], jobs: [], trash: { entries: listed } } } }
    })
    let up = false
    const toasts: string[] = []
    on('ui.toast', async (_, e) => { toasts.push(e.text); return { value: undefined } })
    on('ui.panes', async () => ({ value: up ? [{ id: 'trash', title: 'trash', isShown: true, isFocused: true, isPlaced: true }] : [] }))
    on('ui.open', async () => { up = true; return { value: { isPlaced: true } } })
    await $.command.run({ command: 'trash' })
    const pane = await $.ui.mount({ plugin: 'nibash', surface: 'terminal', component: 'Pane', requestId: 'trash', props: { title: 'trash', isFocused: false } as never })
    expect(await pane.find({ text: /gone\.txt/ })).toBeDefined()
    expect(await pane.find({ text: /\(directory\)/ })).toBeDefined()
    expect(calls[0]).toEqual({ view: 'trash', json: true })
    await pane.press({ key: 'restore:/work/gone.txt' })
    expect(calls.at(-1)).toEqual({ view: 'trash', json: true, restore: '/work/gone.txt' })
    expect(await pane.find({ text: /restored gone\.txt/ })).toBeDefined()
    expect(await pane.find({ key: 'restore:/work/gone.txt' })).toBeUndefined()
    expect(await pane.find({ key: 'restore:/work/old' })).toBeDefined()
    expect(toasts).toEqual(['restored gone.txt'])
  })
})

/** Opens a view pane with its slash command, nib answering every ask with answer, and mounts it. */
async function openView($: Parameters<Parameters<typeof test>[1]>[0], on: Parameters<Parameters<typeof test>[1]>[1], name: string, answer: unknown) {
  mock.clock(on, { now: 43_000 })
  let up = false
  on('mcp.call', async () => ({ value: { content: [], isError: false, structuredContent: answer } }))
  on('ui.panes', async () => ({ value: up ? [{ id: name, title: name, isShown: true, isFocused: true, isPlaced: true }] : [] }))
  on('ui.open', async () => { up = true; return { value: { isPlaced: true } } })
  const ran = await $.command.run({ command: name })
  const pane = await $.ui.mount({ plugin: 'nibash', surface: 'terminal', component: 'Pane', requestId: name, props: { title: name, isFocused: false } as never })
  // The first ask may still be on its way when the pane is drawn; the surface draws again when it lands, a test does so itself.
  await pane.redraw()
  return pane
}

describe('the tokens pane', () => {
  const report = {
    chars: 12_345,
    calls: 3,
    agents: [
      { agent: 'main', calls: 2, chars: 12_000, tools: [{ tool: 'read', calls: 1, chars: 9_000 }, { tool: 'grep', calls: 1, chars: 3_000 }] },
      { agent: 'agent:a1', calls: 1, chars: 345, tools: [{ tool: 'nibash', calls: 1, chars: 345 }] },
    ],
    largest: [{ agent: 'main', tool: 'read', chars: 9_000, call: '{"paths":["big.go"]}' }],
  }

  test('nib answers are read in nib shape only', () => {
    expect(count(1234567)).toBe('1,234,567')
    expect(count(12)).toBe('12')
    expect(parseTokens({ tokens: report })).toEqual(report)
    expect(parseTokens({ tokens: { ...report, calls: 'three' } })).toBeUndefined()
    expect(parseTokens({ tokens: { ...report, agents: [{ agent: 'main' }] } })).toBeUndefined()
    expect(parseTokens({ commands: [], jobs: [] })).toBeUndefined()
  })

  test('/tokens shows the characters by agent and tool, and the largest results', async ($, on) => {
    const pane = await openView($, on, 'tokens', { commands: [], jobs: [], tokens: report })
    for (const text of [/12,345/, /agent:a1/, /grep.*3,000/, /9,000 read/]) expect(await pane.find({ text })).toBeDefined()
  })

  test('with nothing returned yet the pane says so', async ($, on) => {
    const pane = await openView($, on, 'tokens', { commands: [], jobs: [], tokens: { chars: 0, calls: 0, agents: [], largest: [] } })
    expect(await pane.find({ text: /No tool call of nib has returned anything/ })).toBeDefined()
  })
})

describe('the names pane', () => {
  const agents = [
    { agent: 'main', names: [{ name: 'core', directory: 'packages/core', source: 'server', uses: 4 }, { name: 'bewidgets', directory: 'zenit/widgets', source: 'automatic', uses: 1_200 }] },
    { agent: 'agent:a1', names: [] },
  ]

  test('nib answers are read in nib shape only', () => {
    expect(parseNames({ names: { agents } })).toEqual(agents)
    expect(parseNames({ names: { agents: [{ agent: 'main', names: [{ name: 'x', directory: 'y', source: 'defined', uses: -1 }] }] } })).toBeUndefined()
    expect(parseNames({ names: {} })).toBeUndefined()
  })

  test('/names lists each agent with where its names came from and how often they printed', async ($, on) => {
    const pane = await openView($, on, 'names', { commands: [], jobs: [], names: { agents } })
    for (const text of [/main/, /~core = packages\/core/, /automatic, 1,200 paths/, /agent:a1/, /no names/]) expect(await pane.find({ text })).toBeDefined()
  })
})

describe('the seen pane', () => {
  const agents = [
    {
      agent: 'main',
      files: [
        { path: 'src/a.go', tag: '3C4D', lines: 1_200, seen: [[1, 40], [80, 80]], moreRanges: 3, known: 4 },
        { path: 'b.txt', tag: '9F12', lines: 12, anywhere: true, seen: [] },
        { path: 'c.txt', tag: 'AAAA', lines: 5, seen: [] },
      ],
      more: 5,
    },
    { agent: 'agent:a1', files: [] },
  ]

  test('nib answers are read in nib shape only', () => {
    expect(parseSeen({ seen: { agents } })).toMatchObject([{ agent: 'main', files: [{ seen: [[1, 40], [80, 80]] }, {}, {}], more: 5 }, { agent: 'agent:a1', files: [] }])
    expect(parseSeen({ seen: { agents: [{ agent: 'main', files: [{ path: 'a', tag: 'T', lines: 1, seen: [[1]] }] }] } })).toBeUndefined()
    expect(parseSeen({ seen: {} })).toBeUndefined()
  })

  test('/seen shows the lines each agent holds as seen, and the files nib has no record for', async ($, on) => {
    const pane = await openView($, on, 'seen', { commands: [], jobs: [], seen: { agents } })
    for (const text of [/src\/a\.go#3C4D 1,200 lines/, /seen 1-40, 80 and 3 more ranges/, /known 4/, /edits may anchor anywhere/, /none seen/, /and 5 more files/, /nothing held/]) {
      expect(await pane.find({ text })).toBeDefined()
    }
  })
})

describe('the summary indicator and its switch', () => {
  const summarizing = { kind: 'summary', model: 'deepseek/deepseek-v4.1-flash-1017', started: 40_000 }

  test('models being asked and the summaries state are read in nib shape only', () => {
    const answer = { commands: [], jobs: [], models: [summarizing], summaries: { on: true } }
    expect(parse(answer, 43_000)).toEqual({ commands: [], jobs: [], models: [summarizing], summaries: true, at: 43_000 })
    expect(parse({ ...answer, summaries: { on: 'yes' } }, 0)).toBeUndefined()
    expect(parse({ ...answer, models: [{ ...summarizing, started: 'soon' }] }, 0)).toBeUndefined()
    expect(parse({ ...answer, models: 'none' }, 0)).toBeUndefined()
    expect(rows({ commands: [], jobs: [], models: [summarizing, { kind: 'decider', model: 'typesafe/jev-1.14', started: 42_000 }], at: 43_000 }, false)
      .map(row => [row.label, row.time, row.title])).toEqual([['summary', '0:03', 'deepseek/deepseek-v4.1-flash-1017'], ['decider', '0:01', 'typesafe/jev-1.14']])
  })

  test('the band names the model being asked while a call waits, and polling stops when none is', async ($, on) => {
    const clock = mock.clock(on, { now: 43_000 })
    let answer: unknown = { commands: [], jobs: [], models: [summarizing], summaries: { on: true } }
    let asked = 0
    on('mcp.call', async () => {
      asked += 1
      return { value: { content: [], isError: false, structuredContent: answer } }
    })
    on('tool.call', { tool: 'mcp__nib__nibash' }, async () => ({ result: 'done' }))
    on('ui.render', { component: 'AbovePrompt' }, ($, e) => {
      const { Box } = $.ui.resolve(e)
      return <Box key="engine" />
    })
    await $.tool.call({ tool: 'mcp__nib__nibash', command: 'go test ./...' })
    await clock.settle()
    const band = await $.ui.mount({ plugin: 'nibash', surface: 'terminal', component: 'AbovePrompt', props: { hasSurvey: false, isWorking: true, maxRows: 10, bodyColumns: 100 } as never })
    expect((await band.find({ text: /summary 0:03/ }))?.text).toContain('summary 0:03 deepseek/deepseek-v4.1-flash-1017')
    // The call has returned, yet a model is still asked, so nib is asked again.
    const before = asked
    await clock.advance(2_000)
    expect(asked).toBeGreaterThan(before)
    answer = { commands: [], jobs: [], models: [], summaries: { on: true } }
    await clock.advance(1_000)
    await clock.advance(1_000)
    expect(await band.find({ text: /summary/ })).toBeUndefined()
    const after = asked
    await clock.advance(5_000)
    expect(asked).toBe(after)
  })

  test('/nibash summaries turns them on or off, or flips them, through nib', async ($, on) => {
    mock.clock(on, { now: 43_000 })
    const sent: Record<string, unknown>[] = []
    let current: unknown = { on: true }
    on('mcp.call', async (_, e) => {
      sent.push(e.args)
      if (typeof e.args.summaries === 'boolean' && current !== undefined) current = { on: e.args.summaries }
      return { value: { content: [], isError: false, structuredContent: { commands: [], jobs: [], ...(current === undefined ? {} : { summaries: current }) } } }
    })
    const say = async (args: string) => ((await $.command.run({ command: 'nibash', args })) as { text?: string }).text
    expect(await say('summaries off')).toContain('are off')
    expect(sent).toEqual([{ json: true, summaries: false }])
    expect(await say('summaries')).toContain('are on')
    expect(sent.at(-1)).toEqual({ json: true, summaries: true })
    expect(sent.slice(-2)[0]).toEqual({ json: true })
    expect(await say('summaries sometimes')).toBe('usage: /nibash summaries [on|off]')
    expect(await say('whatever')).toBe('usage: /nibash summaries [on|off]')
    // A nib without a summary model has no state to turn.
    current = undefined
    expect(await say('summaries off')).toContain('no summary model')
    expect(await say('summaries')).toContain('no summary model')
  })
})

describe('the band line for a hosted provider that takes long', () => {
  const searching = { agent: 'main', tool: 'zemble_graph_callers', started: 39_000 }

  test('a hosted call is read in nib shape only, and named once it has run a few seconds', () => {
    const answer = { commands: [], jobs: [], calls: [searching] }
    expect(parse(answer, 43_000)).toEqual({ commands: [], jobs: [], calls: [searching], at: 43_000 })
    expect(parse({ ...answer, calls: [{ ...searching, started: 'soon' }] }, 0)).toBeUndefined()
    expect(parse({ ...answer, calls: 'none' }, 0)).toBeUndefined()
    expect(rows({ commands: [], jobs: [], calls: [searching, { agent: 'agent:a1', tool: 'zemble_search', started: 42_000 }], at: 43_000 }, false)
      .map(row => [row.label, row.time, row.title, row.agent])).toEqual([['zemble', '0:04', 'graph_callers', undefined]])
  })

  test('the band names the hosted call that runs long, and the mod asks nib while it runs', async ($, on) => {
    const clock = mock.clock(on, { now: 43_000 })
    const asked: string[] = []
    let calls: unknown[] = [searching]
    on('mcp.call', async (_, e) => {
      asked.push(e.tool)
      return { value: { content: [], isError: false, structuredContent: { commands: [], jobs: [], calls } } }
    })
    let release = () => {}
    on('tool.call', { tool: 'mcp__nib__zemble_graph_callers' }, async () => {
      await new Promise<void>(resolve => (release = resolve))
      return { result: 'done' }
    })
    on('ui.render', { component: 'AbovePrompt' }, ($, e) => {
      const { Box } = $.ui.resolve(e)
      return <Box key="engine" />
    })
    const call = $.tool.call({ tool: 'mcp__nib__zemble_graph_callers' })
    await clock.settle()
    expect(asked).toContain('nibash_status')
    const band = await $.ui.mount({ plugin: 'nibash', surface: 'terminal', component: 'AbovePrompt', props: { hasSurvey: false, isWorking: true, maxRows: 10, bodyColumns: 100 } as never })
    expect((await band.find({ text: /zemble/ }))?.text).toContain('zemble 0:04 graph_callers')
    release()
    await call
    calls = []
    await clock.advance(1_000)
    await clock.advance(1_000)
    expect(await band.find({ text: /zemble/ })).toBeUndefined()
    const after = asked.length
    await clock.advance(5_000)
    expect(asked.length).toBe(after)
  })

  test("nib's own file tools and its status tool start no polling", async ($, on) => {
    const clock = mock.clock(on, { now: 43_000 })
    const asked: string[] = []
    on('mcp.call', async (_, e) => {
      asked.push(e.tool)
      return { value: { content: [], isError: false, structuredContent: { commands: [], jobs: [] } } }
    })
    on('tool.call', { tool: 'mcp__nib__read' }, async () => ({ result: 'done' }))
    on('tool.call', { tool: 'mcp__nib__nibash_status' }, async () => ({ result: 'done' }))
    await $.tool.call({ tool: 'mcp__nib__read' })
    await $.tool.call({ tool: 'mcp__nib__nibash_status' })
    await clock.settle()
    expect(asked).toEqual([])
  })

  test("another server's tool, a zenit-dev test, shows the log nib shapes for it while it runs", async ($, on) => {
    const clock = mock.clock(on, { now: 43_000 })
    const asked: string[] = []
    let models: unknown[] = [{ kind: 'shape', model: 'build.log', started: 40_000 }]
    on('mcp.call', async (_, e) => {
      asked.push(e.tool)
      return { value: { content: [], isError: false, structuredContent: { commands: [], jobs: [], models } } }
    })
    let release = () => {}
    on('tool.call', { tool: 'mcp__zenit-dev__zd_test' }, async () => {
      await new Promise<void>(resolve => (release = resolve))
      return { result: 'done' }
    })
    on('ui.render', { component: 'AbovePrompt' }, ($, e) => {
      const { Box } = $.ui.resolve(e)
      return <Box key="engine" />
    })
    const call = $.tool.call({ tool: 'mcp__zenit-dev__zd_test' })
    await clock.settle()
    expect(asked).toContain('nibash_status')
    const band = await $.ui.mount({ plugin: 'nibash', surface: 'terminal', component: 'AbovePrompt', props: { hasSurvey: false, isWorking: true, maxRows: 10, bodyColumns: 100 } as never })
    expect((await band.find({ text: /shape/ }))?.text).toContain('shape 0:03 build.log')
    release()
    await call
    models = []
    await clock.advance(1_000)
    await clock.advance(1_000)
    expect(await band.find({ text: /shape/ })).toBeUndefined()
    const after = asked.length
    await clock.advance(5_000)
    expect(asked.length).toBe(after)
  })
})

describe('/copy-reply', () => {
  const user = (text: string) => ({ role: 'user' as const, text, toolUses: [] })
  const tool = { role: 'user' as const, text: '', toolUses: [], toolResults: [{ tool_use_id: 't', text: 'ok', isError: false }] }
  const reply = (text: string) => ({ role: 'assistant' as const, text, toolUses: [] })
  const call = (text = '') => ({ role: 'assistant' as const, text, toolUses: [{ tool_use_id: 't', name: 'Read', input: {} }] })
  const REPORT = 'Two things are done.\n\n- one\n- two'
  const answers = (...args: Parameters<typeof replies>) => replies(...args).answers.map(m => m.text.trim())

  test('answers stay in order, a notification starting another turn', () => {
    const said = [user('go'), reply('Done.'), reply(' And checked. '), user('<task-notification>job 1</task-notification>'), reply('The job passed.')]
    expect(answers(said as never)).toEqual(['Done.', 'And checked.', 'The job passed.'])
    expect(replies(said as never).remarks).toBe(0)
    expect(replies([user('go'), call(), tool] as never)).toEqual({ answers: [], remarks: 0 })
  })

  test('a paragraph with a tool call after it in its turn is a remark, whatever its length; a report is not', () => {
    const long = 'I look at the next file, '.repeat(40)
    const said = [user('go'), reply('Looking.'), call(), tool, reply(long), call('And this.'), tool, reply(REPORT), call(), tool, reply('OK.')]
    expect(answers(said as never)).toEqual([REPORT, 'OK.'])
    expect(replies(said as never).remarks).toBe(3)
    for (const text of ['| a | b |\n|---|---|', '## Result\nIt works.', 'Found:\n1. this', '```sh\nls\n```']) {
      expect(answers([reply(text), call()] as never)).toEqual([text])
    }
    for (const text of ['**Found it.** Now the *test*:', 'One line\nand its next.', '-1 is what it returns.']) expect(answers([reply(text), call()] as never)).toEqual([])
  })

  test('while a turn runs, its last paragraph may still be a remark; earlier turns are over', () => {
    const said = [reply('The job passed.'), user('next'), call(), tool, reply(REPORT), reply('Now the test.')]
    expect(answers(said as never, true)).toEqual(['The job passed.', REPORT])
    expect(replies(said as never, true).remarks).toBe(1)
    expect(answers(said as never, false)).toEqual(['The job passed.', REPORT, 'Now the test.'])
    // The user's next message is in and nothing has been written yet: the answer before it is not of the running turn.
    expect(answers([reply('Yes.'), user('next')] as never, true)).toEqual(['Yes.'])
  })

  test('without a noted message, what follows the last one that looks typed counts', () => {
    const said = [reply('Old.'), user('<pasted_content id="1">a log</pasted_content>'), reply('New.'), user('<command-name>/copy-reply</command-name>'), user('[Request interrupted by user]'), tool, reply('Newer.')]
    expect(answers(sinceTyped(said as never))).toEqual(['New.', 'Newer.'])
    expect(answers(sinceTyped([reply('All there is.')] as never))).toEqual(['All there is.'])
  })

  test('copies everything since the message the user sent, notifications and agents aside, then what is new since that copy, and says so in a line', async ($, on) => {
    const clock = mock.clock(on, { now: 43_000 })
    mock.session(on)
    on('turn.start', (_, e) => ({ turnId: e.turnId }) as never)
    on('turn.complete', (_, e) => ({ text: e.answer }) as never)
    let conversation = [{ ...user('first'), uuid: 'u1' }, { ...reply('Answer one.'), uuid: 'a1' }]
    const reads: unknown[] = []
    on('session.messages', async (_, e) => {
      reads.push(e)
      const args = e as { last?: number; after?: string }
      if (args.last !== undefined) return { value: conversation.slice(-args.last) }
      const at = conversation.findIndex(m => m.uuid === args.after)
      return { value: at < 0 ? { deny: 'gone' } : conversation.slice(at + 1) }
    })
    const copied: string[] = []
    let took: { isCopied: true } | { isCopied: false; reason: 'no-clipboard' } = { isCopied: true }
    on('ui.copy', async (_, e) => {
      copied.push(e.text)
      return { value: took }
    })
    const lines: string[] = []
    on('session.append', { door: 'note' }, (_, e, next) => {
      // A notice (system) is a row the model never reads, and one with a name is drawn.
      expect(e.message).toMatchObject({ type: 'system', name: 'nibash.copy' })
      lines.push((e.message.content as { text: string }[]).map(block => block.text).join().replace(/^\/copy-reply: /, ''))
      return next(e)
    })
    const append = async (door: string, origin: unknown, uuid: string, message: ReturnType<typeof user>, agentId?: string) => {
      conversation = [...conversation, { ...message, uuid }]
      await $.session.append({ door, origin, uuid, message: { type: message.role, role: message.role, content: [{ type: 'text', text: message.text }] }, ...(agentId === undefined ? {} : { agentId }) } as never)
      await clock.settle()
    }
    // Each run leaves one line in the conversation, and no answer of the command's own.
    const run = async (args = '') => {
      const before = lines.length
      expect(((await $.command.run({ command: 'copy-reply', args } as never)) as { text?: string }).text).toBeUndefined()
      expect(lines.length).toBe(before + 1)
    }

    await append('prompt', { kind: 'composer' }, 'u2', user('second'))
    await run()
    expect(copied).toEqual([])
    expect(lines.at(-1)).toContain('wrote nothing since your last message')
    // The answer from before that message is what `last` still finds.
    await run('last')
    expect(copied).toEqual(['Answer one.'])
    await $.turn.start({ text: 'second', turnId: 't2' } as never)
    conversation = [...conversation, { ...reply('Looking.'), uuid: 'a2' }]
    await run()
    expect(copied.length).toBe(1)
    expect(lines.at(-1)).toBe('Nothing copied: only 1 short remark since your last message.')
    // A subagent's turn that ends does not end the main agent's.
    await $.turn.complete({ turnId: 'x', agentId: 'agent-1', answer: '', durationMs: 1, isAborted: false, reason: 'answer' } as never)
    await run()
    expect(copied.length).toBe(1)
    conversation = [...conversation, { ...call(), uuid: 'c2' }, { ...tool, uuid: 'r2' }, { ...reply('Found it.'), uuid: 'a3' }]
    await $.turn.complete({ turnId: 't2', answer: 'Found it.', durationMs: 1, isAborted: false, reason: 'answer' } as never)
    // A job's notification and a subagent's own prompt are not the user's message.
    await append('prompt', { kind: 'task-notification' }, 'n1', user('<task-notification>'))
    await append('prompt', { kind: 'composer' }, 'x1', user('to an agent'), 'agent-1')
    conversation = [...conversation.filter(m => m.uuid !== 'x1'), { ...reply('The job passed.'), uuid: 'a4' }]
    await run()
    expect(copied.at(-1)).toBe('Found it.\n---\nThe job passed.')
    expect(lines.at(-1)).toBe('Copied 2 messages, 29 characters; left out 1 short remark.')
    await run('last')
    expect(copied.at(-1)).toBe('The job passed.')
    // Nothing new was written: the same again, and the line says so.
    await run()
    expect(copied.at(-1)).toBe('Found it.\n---\nThe job passed.')
    expect(lines.at(-1)).toBe('Nothing new since the last copy; copied again: 2 messages, 29 characters; left out 1 short remark.')
    // What comes after a copy is copied alone, two messages of one turn parted as well; `all` takes everything.
    await append('prompt', { kind: 'task-notification' }, 'n2', user('<task-notification>'))
    conversation = [...conversation, { ...reply(REPORT), uuid: 'a7' }, { ...call(), uuid: 'c3' }, { ...tool, uuid: 'r3' }, { ...reply('All set.'), uuid: 'a8' }]
    await run()
    expect(copied.at(-1)).toBe(`${REPORT}\n---\nAll set.`)
    expect(lines.at(-1)).toBe(`Copied 2 messages since the last copy, ${REPORT.length + 13} characters.`)
    await run('all')
    expect(copied.at(-1)).toBe(`Found it.\n---\nThe job passed.\n---\n${REPORT}\n---\nAll set.`)
    // Claude Code's /copy is a copy to go on from too, unless it copied nothing, and so is `last`.
    const later = async (text: string) => {
      await append('prompt', { kind: 'task-notification' }, `n-${text}`, user('<task-notification>'))
      conversation = [...conversation, { ...reply(text), uuid: `a-${text}` }]
    }
    const copy = async (uuid: string, printed: string) => {
      await append('command', { kind: 'composer' }, `${uuid}-name`, user('<command-name>/copy</command-name>'))
      await append('command', { kind: 'composer' }, uuid, user(`<local-command-stdout>${printed}</local-command-stdout>`))
    }
    await later('One more.')
    await copy('p1', 'Copied to clipboard (9 characters, 1 line)')
    await later('And another.')
    await run()
    expect(copied.at(-1)).toBe('And another.')
    expect(lines.at(-1)).toBe('Copied 1 message since the last copy, 12 characters.')
    await later('Third.')
    await copy('p2', 'Only 6 assistant messages available to copy')
    await later('Fourth.')
    await run()
    expect(copied.at(-1)).toBe('Third.\n---\nFourth.')
    await later('Fifth.')
    await later('Sixth.')
    await run('last')
    expect(copied.at(-1)).toBe('Sixth.')
    await later('Seventh.')
    await run()
    expect(copied.at(-1)).toBe('Seventh.')
    for (const [i, where] of ['Copied to tmux buffer', "Sent to your terminal's clipboard"].entries()) {
      await later(`Before ${i}.`)
      await copy(`p3-${i}`, `${where} (8 characters, 1 line)\nPaste with prefix + ]`)
      await later(`After ${i}.`)
      await run()
      expect(copied.at(-1)).toBe(`After ${i}.`)
    }
    // A message folded into the running turn is the user's last one too, and the copies before it no longer count.
    await append('delivery', { kind: 'composer' }, 'u3', user('and also this'))
    conversation = [...conversation, { ...reply('That too.'), uuid: 'a5' }]
    await run()
    expect(copied.at(-1)).toBe('That too.')
    expect(lines.at(-1)).toBe('Copied 1 message, 9 characters.')
    // A compaction took the row: the last message that looks typed counts.
    conversation = [{ ...user('a summary'), uuid: 's1' }, { ...reply('After.'), uuid: 'a6' }]
    await run()
    expect(copied.at(-1)).toBe('After.')
    const before = copied.length
    await run('everything')
    expect(lines.at(-1)).toBe('usage: /copy-reply [all|last]')
    expect(copied.length).toBe(before)
    took = { isCopied: false, reason: 'no-clipboard' }
    await run()
    expect(lines.at(-1)).toContain('did not take it (no-clipboard)')
  })

  test('the command runs while the assistant works', async ($, on) => {
    const specs: { name: string; immediate?: boolean }[] = []
    on('command.register', async (_, e) => {
      specs.push(e as never)
      return { value: { command: (e as { name: string }).name } } as never
    })
    on('session.start', (_, e) => ({ cwd: e.cwd }) as never)
    await $.session.start({ source: 'startup', cwd: '/' } as never)
    expect(specs.find(s => s.name === 'copy-reply')?.immediate).toBe(true)
  })
})
