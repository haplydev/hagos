import { expect, test } from 'claude-code/testing'

const row = (text: string) =>
  ({
    plugin: 'agentctl-photos',
    component: 'UserMessage',
    requestId: 'msg_1',
    props: { text, origin: { kind: 'unclassified' }, isExpanded: false },
  }) as const

const stat = (realPath: string, kind: 'file' | 'dir' = 'file') => ({ value: { kind, size: 1, mtimeMs: 0, isLink: false, realPath } })

const ran = (stdout = '', exitCode = 0) => ({
  value: { exitCode, stdout, stderr: '', isStdoutTruncated: false, isStderrTruncated: false },
})

test('a prompt that names an upload gets the picture under it', async ($, on) => {
  on('session.cwd', () => ({ value: '/w' }))
  on('fs.stat', ($, e) => stat(e.path, e.path === '/w' ? 'dir' : 'file'))
  on('process.run', ($, e) =>
    ran(e.argv.includes('-g') ? 'pixelWidth: 1200\n  pixelHeight: 600\n' : e.argv[0] === 'sh' ? '/Users/me/.cache/agentctl/shown\n' : ''),
  )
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
  on('fs.stat', ($, e) => stat(e.path, e.path === '/w' ? 'dir' : 'file'))
  on('process.run', ($, e) => (e.argv[0] === 'sips' ? ran('', 1) : ran('/Users/me/.cache/agentctl/shown\n')))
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

test('an upload that is a link out of the worktree is not read', async ($, on) => {
  const argvs: string[] = []
  on('session.cwd', () => ({ value: '/w' }))
  on('fs.stat', ($, e) => stat(e.path === '/w' ? '/w' : '/etc/secret.png', e.path === '/w' ? 'dir' : 'file'))
  on('process.run', ($, e) => {
    argvs.push(e.argv.join(' '))
    return ran('pixelWidth: 10\n  pixelHeight: 10\n')
  })
  on('ui.render', ($, e) => {
    const { Text } = $.ui.resolve(e)
    return <Text>engine</Text>
  })
  const ui = await $.ui.mount({ ...row('look: .agentctl/uploads/link.png'), surface: 'terminal' })
  expect(await ui.find({ type: 'Image' })).toBeUndefined()
  expect(argvs.length).toBe(0)
  await ui.unmount()
})

test('an upload swapped for a link while sips reads it is dropped', async ($, on) => {
  const argvs: string[] = []
  let stats = 0
  on('session.cwd', () => ({ value: '/w' }))
  on('fs.stat', ($, e) => {
    if (e.path === '/w') return stat('/w', 'dir')
    stats += 1
    return stat(stats === 1 ? e.path : '/etc/secret.png')
  })
  on('process.run', ($, e) => {
    argvs.push(e.argv[0] ?? '')
    return ran(e.argv[0] === 'sh' ? '/Users/me/.cache/agentctl/shown\n' : 'pixelWidth: 10\n  pixelHeight: 10\n')
  })
  on('ui.render', ($, e) => {
    const { Text } = $.ui.resolve(e)
    return <Text>engine</Text>
  })
  const ui = await $.ui.mount({ ...row('look: .agentctl/uploads/swap.png'), surface: 'terminal' })
  expect(await ui.find({ type: 'Image' })).toBeUndefined()
  expect(argvs).toEqual(['sh', 'sips', 'rm'])
  await ui.unmount()
})
