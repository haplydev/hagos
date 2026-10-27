import { expect, test } from 'claude-code/testing'

const REVIEW = `# Review of hanse/foo

Mostly fine. One bug in the parser.

## 1. Off by one in the loop

**Severity:** high · **Where:** \`review.go:120-140\`

The loop skips the last line.

**Fix:** use \`<=\`.

---

## 2. Missing test

**Severity:** low · **Where:** \`a.go:1\`, \`b.go:2-3\`

No test for empty input.
`

const output = (filePath: string) => ({
  type: 'text',
  file: { filePath, content: REVIEW, numLines: 20, startLine: 1, totalLines: 20 },
})

const row = (file_path: string) =>
  ({
    plugin: 'agentctl-review',
    component: 'ToolResult',
    requestId: 'toolu_1',
    props: { tool_use_id: 'toolu_1', tool: 'Read', output: output(file_path), isErrored: false, isExpanded: false },
  }) as const

test('a review read draws as a card with each finding', async ($, on) => {
  on('ui.render', ($, e) => {
    const { Text } = $.ui.resolve(e)
    return <Text>engine</Text>
  })
  for (const surface of ['terminal', 'desktop'] as const) {
    const ui = await $.ui.mount({ ...row('/w/.agentctl/review.md'), surface })
    expect((await ui.find({ type: 'Text', text: /Review of hanse\/foo/ }))?.text).toContain('Review of hanse/foo')
    expect((await ui.find({ type: 'Text', text: /2 findings/ }))?.text).toContain('2 findings')
    expect((await ui.find({ type: 'Text', text: /HIGH/ }))?.text).toContain('HIGH')
    expect((await ui.find({ type: 'Text', text: /review\.go:120-140/ }))?.text).toContain('review.go:120-140')
    expect((await ui.find({ type: "Text", text: /a\.go:1, b\.go:2-3/ }))?.text).toContain("a.go:1, b.go:2-3")
    expect(await ui.find({ type: 'Text', text: /engine/ })).toBeUndefined()
    await ui.unmount()
  }
})

test('another Read is left to the engine', async ($, on) => {
  on('ui.render', ($, e) => {
    const { Text } = $.ui.resolve(e)
    return <Text>engine</Text>
  })
  const ui = await $.ui.mount({ ...row('/w/main.go'), surface: 'terminal' })
  expect((await ui.find({ type: 'Text', text: /engine/ }))?.text).toBe('engine')
  await ui.unmount()
})

test('a folded group keeps its line and gets the card under it', async ($, on) => {
  on('ui.render', ($, e) => {
    const { Text } = $.ui.resolve(e)
    return <Text>Read 2 files</Text>
  })
  const call = (id: string, path: string) => ({
    tool_use_id: id, tool: 'Read', input: { file_path: path },
    isRunning: false, isErrored: false, isInterrupted: false, output: output(path),
  })
  const ui = await $.ui.mount({
    plugin: 'agentctl-review', component: 'ToolGroup', requestId: 'g1', surface: 'terminal',
    props: { calls: [call('a', '/w/main.go'), call('b', '/w/.agentctl/review.md')], isActive: false, isExpanded: false },
  })
  expect((await ui.find({ type: 'Text', text: /Read 2 files/ }))?.text).toBe('Read 2 files')
  expect((await ui.find({ type: 'Text', text: /REVIEWER/ }))?.text).toContain('REVIEWER')
  await ui.unmount()
})

const taskRow = (text: string) =>
  ({
    plugin: 'agentctl-review',
    component: 'UserMessage',
    requestId: 'msg_1',
    props: { text, origin: { kind: 'unclassified' }, isExpanded: false },
  }) as const

test('a task file prompt shows the task in a card', async ($, on) => {
  on('fs.read', () => ({ value: '# Charging\n\nMake the buffers a share of the range.' }))
  on('ui.render', ($, e) => {
    const { Text } = $.ui.resolve(e)
    return <Text>engine</Text>
  })
  for (const surface of ['terminal', 'desktop'] as const) {
    const ui = await $.ui.mount({
      ...taskRow('Your task is in .agentctl/prompt-charging.md. Read it and do what it says.'),
      surface,
    })
    expect((await ui.find({ type: 'Text', text: /TASK/ }))?.text).toContain('TASK')
    expect((await ui.find({ type: 'Markdown' }))?.text).toContain('share of the range')
    expect(await ui.find({ type: 'Text', text: /engine/ })).toBeUndefined()
    await ui.unmount()
  }
})

test('any other prompt is left to the engine', async ($, on) => {
  on('ui.render', ($, e) => {
    const { Text } = $.ui.resolve(e)
    return <Text>engine</Text>
  })
  const ui = await $.ui.mount({ ...taskRow('Fix the tests'), surface: 'terminal' })
  expect((await ui.find({ type: 'Text', text: /engine/ }))?.text).toBe('engine')
  await ui.unmount()
})

test('a shell cat of the review, folded into a group, gets the card', async ($, on) => {
  on('ui.render', ($, e) => {
    const { Text } = $.ui.resolve(e)
    return <Text>Read 1 file</Text>
  })
  const bash = (id: string, command: string, stdout: string) => ({
    tool_use_id: id, tool: 'Bash', input: { command },
    isRunning: false, isErrored: false, isInterrupted: false, output: { stdout, stderr: '' },
  })
  const ui = await $.ui.mount({
    plugin: 'agentctl-review', component: 'ToolGroup', requestId: 'g2', surface: 'terminal',
    props: {
      calls: [bash('a', 'cat .agentctl/review.md', REVIEW), bash('b', 'cat notes.md', REVIEW)],
      isActive: false, isExpanded: false,
    },
  })
  expect((await ui.find({ type: 'Text', text: /Read 1 file/ }))?.text).toBe('Read 1 file')
  expect((await ui.find({ type: 'Text', text: /2 findings/ }))?.text).toContain('2 findings')
  await ui.unmount()
})

test('the handover prompt shows the review it names', async ($, on) => {
  const read: string[] = []
  on('fs.read', (_, e) => {
    read.push(String((e as { path?: unknown }).path))
    return { value: REVIEW }
  })
  on('ui.render', ($, e) => {
    const { Text } = $.ui.resolve(e)
    return <Text>engine</Text>
  })
  const ui = await $.ui.mount({
    ...taskRow(
      'A reviewer looked at your changes. The findings are in .agentctl/review-1a2b3c4d.md. Read them, fix the ones you agree with, and explain briefly why for any you skip. Run the relevant tests. Do not commit .agentctl/review-1a2b3c4d.md.',
    ),
    requestId: 'msg_2',
    surface: 'terminal',
  })
  expect((await ui.find({ type: 'Text', text: /REVIEWER/ }))?.text).toContain('REVIEWER')
  expect((await ui.find({ type: 'Text', text: /2 findings/ }))?.text).toContain('2 findings')
  expect(read.length === 1 && read[0]!.endsWith('/.agentctl/review-1a2b3c4d.md')).toBe(true)
  await ui.unmount()
})
