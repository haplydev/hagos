import { expect, test } from 'claude-code/testing'

const ran = (stdout = '', exitCode = 0, stderr = '') => ({
  value: { exitCode, stdout, stderr, isStdoutTruncated: false, isStderrTruncated: false },
})

const start = { cwd: '/w', surface: 'terminal', isInteractive: true } as const

// /destroy as the person types it at the prompt.
const typed = (args = '') =>
  ({ command: 'destroy', args, origin: { kind: 'composer' }, presentation: { isFullscreen: false, columns: 100 } }) as const

test('in an agentctl worktree /destroy runs agentctl destroy', async ($, on) => {
  const registered: string[] = []
  const argvs: string[][] = []
  const cwds: (string | undefined)[] = []
  on('session.cwd', () => ({ value: '/w' }))
  on('env.get', ($, e) => ({ value: e.name === 'AGENTCTL_WORKTREE' ? 'repo-task' : undefined }))
  on('command.register', ($, e) => {
    registered.push(e.name)
    return { value: { command: e.name } }
  })
  on('session.start', (_, e) => ({ cwd: e.cwd }))
  on('process.run', ($, e) => {
    argvs.push([...e.argv])
    cwds.push(e.init?.cwd)
    return ran('task will be destroyed in about 8 seconds\n')
  })

  await $.session.start(start)
  expect(registered).toEqual(['destroy'])

  const out = await $.command.run(typed(' --keep-branch '))
  expect(argvs).toEqual([['agentctl', 'destroy', '--keep-branch']])
  expect(cwds).toEqual(['/w'])
  expect(out.text).toBe('task will be destroyed in about 8 seconds')
  expect(out.isTextDisplayOnly).toBe(true)
})

test('outside an agentctl worktree there is no /destroy', async ($, on) => {
  const registered: string[] = []
  on('env.get', () => ({ value: undefined }))
  on('command.register', ($, e) => {
    registered.push(e.name)
    return { value: { command: e.name } }
  })
  on('session.start', (_, e) => ({ cwd: e.cwd }))

  await $.session.start(start)
  expect(registered).toEqual([])
})

test('work that would be lost: it says how to destroy anyway', async ($, on) => {
  on('session.cwd', () => ({ value: '/w' }))
  on('process.run', () => ran('', 1, 'task has work that would be lost:\n  2 unpushed commits\n'))

  const out = await $.command.run(typed())
  expect(out.text).toBe('task has work that would be lost:\n  2 unpushed commits\nTo destroy it anyway: /destroy --force')
})

test('another argument runs nothing', async ($, on) => {
  let runs = 0
  on('process.run', () => {
    runs++
    return ran()
  })

  const out = await $.command.run(typed('other-task'))
  expect(runs).toBe(0)
  expect(out.text).toContain('Unknown: other-task')
})

test('agentctl missing: it says so', async ($, on) => {
  on('session.cwd', () => ({ value: '/w' }))
  on('process.run', () => {
    throw new Error('spawn agentctl ENOENT')
  })

  const out = await $.command.run(typed())
  expect(out.text).toContain('Is agentctl on PATH?')
})
