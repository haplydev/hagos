import type { Register } from 'claude-code'

// The flags /destroy passes on to agentctl destroy. A name is not taken:
// /destroy is for the worktree the session runs in.
const flags = new Set(['--force', '--keep-branch', '--dry-run', '-n'])

const usage = 'Usage: /destroy [--force] [--keep-branch] [--dry-run]'

// /destroy runs `agentctl destroy` in the session's folder, so the user can
// destroy the worktree without a turn of the model. agentctl starts the
// removal and returns at once; about 8 seconds later it closes the Herdr
// workspace, and this session with it.
export const register: Register = on => {
  on('session.start', async ($, e, next) => {
    // agentctl sets it for the agents it starts (startAgent in main.go).
    if (await $.env.get('AGENTCTL_WORKTREE')) {
      await $.command.register({
        name: 'destroy',
        description: 'Destroy this agentctl worktree (agentctl destroy), without asking the model',
        argumentHint: '[--force] [--keep-branch] [--dry-run]',
        immediate: true,
      })
    }
    return next(e)
  })

  on('command.run', { command: 'destroy' }, async ($, e) => {
    const args = (e.args ?? '').split(/\s+/).filter(Boolean)
    const bad = args.filter(a => !flags.has(a))
    if (bad.length > 0) {
      return { text: `Unknown: ${bad.join(' ')}\n${usage}`, isTextDisplayOnly: true }
    }
    let text: string
    try {
      const out = await $.process.run(['agentctl', 'destroy', ...args], {
        cwd: await $.session.cwd(), // destroy finds its worktree from here
        timeoutMs: 60_000,
      })
      text = [out.stdout, out.stderr].map(s => s.trim()).filter(Boolean).join('\n')
      if (out.exitCode !== 0 && !args.includes('--force') && /would be lost/.test(text)) {
        text += '\nTo destroy it anyway: /destroy --force'
      }
      if (!text) text = out.exitCode === 0 ? 'Done.' : `agentctl destroy failed (exit ${out.exitCode}).`
    } catch (err) {
      text = `Could not run agentctl destroy: ${err instanceof Error ? err.message : String(err)}. Is agentctl on PATH?`
    }
    return { text, isTextDisplayOnly: true }
  })
}
