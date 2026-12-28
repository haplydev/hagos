// Play the captured output in xterm.js. Every tab renders a different
// subsequence of frames, so draw the terminal at t from a clean screen.
export async function openTerminal({ repo, name, list, preview }) {
  await document.fonts.load('500 35px "IBM Plex Mono"');
  const term = new window.Terminal({
    cols: 68, rows: 13, fontSize: 35, fontFamily: '"IBM Plex Mono", monospace',
    fontWeight: '500', fontWeightBold: '600', lineHeight: 1.3, convertEol: true,
    cursorInactiveStyle: 'block', scrollback: 0,
    theme: {
      background: '#0c121c', foreground: '#f1f5fb', cursor: '#ffb000',
      green: '#72dcb0', yellow: '#ffb000', blue: '#80c0ff', brightBlack: '#91a3bd', brightYellow: '#ffb000',
    },
  });
  term.open(document.querySelector('#emulator'));

  const prompt = '\x1b[32m❯\x1b[0m ';
  const folder = (path, branch) => `\x1b[1;34m~/dev/${path}\x1b[0;33m  ${branch}\x1b[0m\n`;
  const worktrees = list.replace(/(\.worktrees\/\w+)/g, '\x1b[33m$1\x1b[0m')
    .replace(/(\w{7}) (\[.*\])/g, '\x1b[90m$1\x1b[0m \x1b[32m$2\x1b[0m');
  const path = '.worktrees/' + name;

  return async (t) => {
    const type = (text, at) => text.slice(0, Math.max(0, Math.floor((t - at) * 23)));
    let screen = folder(repo, 'main') + prompt + type('git worktree list', 24.65);
    if (t >= 25.55) screen += '\n' + worktrees + '\n\n' + prompt + type('cd ' + path, 26.65);
    if (t >= 27.55) screen += '\n' + folder(repo + '/' + path, 'demo/' + name) + prompt + type('node preview.mjs', 27.65);
    if (t >= 28.5) screen += '\n\n\x1b[1;33m' + preview + '\x1b[0m\n\n' + prompt;

    term.focus();
    await new Promise((resolve) => term.write('\x1b[2J\x1b[H' + screen, resolve));
    // write() runs the parser. Wait for the DOM renderer too.
    await new Promise((resolve) => {
      const listener = term.onRender(() => {
        listener.dispose();
        resolve();
      });
      term.refresh(0, term.rows - 1);
    });
  };
}
