import { expect, test } from 'claude-code/testing'

const row = (text: string) =>
  ({
    plugin: 'agentctl-photos',
    component: 'UserMessage',
    requestId: 'msg_1',
    props: { text, origin: { kind: 'unclassified' }, isExpanded: false },
  }) as const

const ran = (stdout = '', exitCode = 0) => ({
  value: { exitCode, stdout, stderr: '', isStdoutTruncated: false, isStderrTruncated: false },
})

test('a prompt that names an upload gets the picture under it', async ($, on) => {
  on('session.cwd', () => ({ value: '/w' }))
  on('process.run', ($, e) => ran(e.argv.includes('-g') ? 'pixelWidth: 1200\n  pixelHeight: 600\n' : ''))
  on('ui.render', ($, e) => {
    const { Text } = $.ui.resolve(e)
    return <Text>engine</Text>
  })
  const ui = await $.ui.mount({
    ...row('Photo from the phone, look at it: .agentctl/uploads/photo-1.jpg'),
    surface: 'terminal',
  })
  expect((await ui.find({ type: 'Text', text: /engine/ }))?.text).toBe('engine')
  expect(await ui.find({ type: 'Image' })).toBeDefined()
  await ui.unmount()
})

test('a picture sips cannot read, and another prompt, are left alone', async ($, on) => {
  on('session.cwd', () => ({ value: '/w' }))
  on('process.run', () => ran('', 1))
  on('ui.render', ($, e) => {
    const { Text } = $.ui.resolve(e)
    return <Text>engine</Text>
  })
  for (const text of ['look: .agentctl/uploads/broken.jpg', 'fix the bug in main.go']) {
    const ui = await $.ui.mount({ ...row(text), surface: 'terminal' })
    expect((await ui.find({ type: 'Text', text: /engine/ }))?.text).toBe('engine')
    expect(await ui.find({ type: 'Image' })).toBeUndefined()
    await ui.unmount()
  }
})
