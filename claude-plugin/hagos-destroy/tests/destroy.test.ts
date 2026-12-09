import { expect, test } from 'claude-code/testing'

const ran = (stdout = '', exitCode = 0, stderr = '') => ({
  value: { exitCode, stdout, stderr, isStdoutTruncated: false, isStderrTruncated: false },
})

// /hagos <args> as the person types it at the prompt.
const typed = (args = '') =>
  ({ command: 'hagos', args, origin: { kind: 'composer' }, presentation: { isFullscreen: false, columns: 100 } }) as const

const inWorktree = (name = 'HAGOS_WORKTREE') => ($: unknown, e: { name: string }) => ({
  value: e.name === name ? 'repo-task' : undefined,
})

test('in a Hagos worktree /hagos destroy runs hagos destroy', async ($, on) => {
  const argvs: string[][] = []
  const cwds: (string | undefined)[] = []
  let skill = 0
  on('session.cwd', () => ({ value: '/w' }))
  on('env.get', inWorktree())
  on('command.run', () => {
    skill++
    return { text: 'skill' }
  })
  on('process.run', ($, e) => {
    argvs.push([...e.argv])
    cwds.push(e.init?.cwd)
    return ran('task will be destroyed in about 8 seconds\n')
  })

  const out = await $.command.run(typed(' destroy  --keep-branch '))
  expect(argvs).toEqual([['hagos', 'destroy', '--keep-branch']])
  expect(cwds).toEqual(['/w'])
  expect(skill).toBe(0)
  expect(out.text).toBe('task will be destroyed in about 8 seconds')
  expect(out.isTextDisplayOnly).toBe(true)
})

test('agents started before the rename have AGENTCTL_WORKTREE', async ($, on) => {
  let runs = 0
  on('session.cwd', () => ({ value: '/w' }))
  on('env.get', inWorktree('AGENTCTL_WORKTREE'))
  on('process.run', () => {
    runs++
    return ran('ok')
  })

  await $.command.run(typed('destroy'))
  expect(runs).toBe(1)
})

test('other /hagos words go on to the skill', async ($, on) => {
  let runs = 0
  const skill: string[] = []
  on('env.get', inWorktree())
  on('command.run', ($, e) => {
    skill.push(e.args)
    return { text: 'skill' }
  })
  on('process.run', () => {
    runs++
    return ran()
  })

  for (const args of ['', 'ship it', 'destroyed?', 'Destroy']) {
    expect((await $.command.run(typed(args))).text).toBe('skill')
  }
  expect(skill).toEqual(['', 'ship it', 'destroyed?', 'Destroy'])
  expect(runs).toBe(0)
})

test('outside a Hagos worktree /hagos destroy goes on to the skill', async ($, on) => {
  let runs = 0
  on('env.get', () => ({ value: undefined }))
  on('command.run', () => ({ text: 'skill' }))
  on('process.run', () => {
    runs++
    return ran()
  })

  const out = await $.command.run(typed('destroy'))
  expect(out.text).toBe('skill')
  expect(runs).toBe(0)
})

test('work that would be lost: it says how to destroy anyway', async ($, on) => {
  on('session.cwd', () => ({ value: '/w' }))
  on('env.get', inWorktree())
  on('process.run', () => ran('', 1, 'task has work that would be lost:\n  2 unpushed commits\n'))

  const out = await $.command.run(typed('destroy'))
  expect(out.text).toBe('task has work that would be lost:\n  2 unpushed commits\nTo destroy it anyway: /hagos destroy --force')
})

test('another argument runs nothing', async ($, on) => {
  let runs = 0
  on('env.get', inWorktree())
  on('process.run', () => {
    runs++
    return ran()
  })

  const out = await $.command.run(typed('destroy other-task'))
  expect(runs).toBe(0)
  expect(out.text).toBe('Unknown: other-task\nUsage: /hagos destroy [--force] [--keep-branch] [--dry-run]')
})

test('hagos missing: it says so', async ($, on) => {
  on('session.cwd', () => ({ value: '/w' }))
  on('env.get', inWorktree())
  on('process.run', () => {
    throw new Error('spawn hagos ENOENT')
  })

  const out = await $.command.run(typed('destroy'))
  expect(out.text).toContain('Is hagos on PATH?')
})
