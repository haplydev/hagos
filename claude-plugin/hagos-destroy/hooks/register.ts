import type { Register } from 'claude-code'

// The flags /hagos destroy passes on to hagos destroy. A name is not
// taken: /hagos destroy is for the worktree the session runs in.
const flags = new Set(['--force', '--keep-branch', '--dry-run', '-n'])

const usage = 'Usage: /hagos destroy [--force] [--keep-branch] [--dry-run]'

// /hagos destroy runs `hagos destroy` in the session's folder, so the
// user can destroy the worktree without a turn of the model. Hagos starts
// the removal and returns at once; about 8 seconds later it closes the
// Herdr workspace, and this session with it.
//
// /hagos is the Hagos skill (Hagos installs it in ~/.claude/skills/hagos).
// This hook only takes the runs that start with "destroy"; every other
// /hagos goes on to the skill and the model. It registers no command of
// its own: the skill holds the name, so a second one would not show. When
// the model loads the skill itself (the Skill tool), no command runs, so
// this hook does not see it.
export const register: Register = on => {
  on('command.run', { command: 'hagos' }, async ($, e, next) => {
    const [first, ...args] = (e.args ?? '').split(/\s+/).filter(Boolean)
    if (first !== 'destroy') return next(e)
    // Hagos sets it for the agents it starts (startAgent in main.go);
    // AGENTCTL_WORKTREE in agents started before the rename.
    if (!(await $.env.get('HAGOS_WORKTREE')) && !(await $.env.get('AGENTCTL_WORKTREE'))) return next(e)
    const bad = args.filter(a => !flags.has(a))
    if (bad.length > 0) {
      return { text: `Unknown: ${bad.join(' ')}\n${usage}`, isTextDisplayOnly: true }
    }
    let text: string
    try {
      const out = await $.process.run(['hagos', 'destroy', ...args], {
        cwd: await $.session.cwd(), // destroy finds its worktree from here
        timeoutMs: 60_000,
      })
      text = [out.stdout, out.stderr].map(s => s.trim()).filter(Boolean).join('\n')
      if (out.exitCode !== 0 && !args.includes('--force') && /would be lost/.test(text)) {
        text += '\nTo destroy it anyway: /hagos destroy --force'
      }
      if (!text) text = out.exitCode === 0 ? 'Done.' : `hagos destroy failed (exit ${out.exitCode}).`
    } catch (err) {
      text = `Could not run hagos destroy: ${err instanceof Error ? err.message : String(err)}. Is hagos on PATH?`
    }
    return { text, isTextDisplayOnly: true }
  })
}
