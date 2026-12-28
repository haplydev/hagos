// A conversation in Herdr's Codex tab. Every tab rendering the film
// visits different frames, so draw the exchange from scratch at t.
export async function openTerminal(pr, time) {
  await document.fonts.load('500 20px "IBM Plex Mono"');
  const term = new window.Terminal({
    cols: 44, rows: 8, fontSize: 20, fontFamily: '"IBM Plex Mono", monospace',
    fontWeight: '500', fontWeightBold: '600', lineHeight: 1.08, convertEol: true,
    drawBoldTextInBrightColors: false,
    cursorInactiveStyle: 'block', scrollback: 0,
    theme: {
      background: '#0d1117', foreground: '#e6edf3', cursor: '#ffb000',
      green: '#72dcb0', yellow: '#ffb000', blue: '#c2e0ff',
    },
  });
  term.open(document.querySelector('#emulator'));

  const dot = document.querySelector('#console .ws.on .d');
  const badge = document.querySelector('#console .ws.on .pr');
  const agent = '\x1b[32m•\x1b[0m ';
  const message = 'Ship it';

  return async (t) => {
    const sent = t >= 26.55;
    const opened = t >= 27.95;
    dot.className = 'd ' + (opened ? 'done' : sent ? 'working' : 'blocked');
    badge.hidden = !opened;

    // Only the user's message is typed. The tool call appears as an
    // action by the agent after the message leaves the composer.
    const typed = message.slice(0, Math.max(0, Math.floor((t - 25.15) * 8)));
    let screen = agent + 'The next pass over Oslo is at \x1b[1;33m' + time + '\x1b[0m.\n  Should I open a PR?\n\n';
    screen += '\x1b[1;34;48;2;32;55;87m\x1b[K › ' + typed + '\x1b[0m';
    if (sent) {
      screen += '\x1b[?25l\n\n' + agent + (opened ? 'Ran' : 'Running') + ' \x1b[1mhagos ship\x1b[0m';
      if (opened) screen += '\n\n' + agent + '\x1b[1;33mPR #' + pr + '\x1b[0m is ready for review.';
    }

    term.focus();
    await new Promise((resolve) => term.write('\x1b[?25h\x1b[2J\x1b[H' + screen, resolve));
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
