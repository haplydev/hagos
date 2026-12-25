// The clock of a scene. A scene says what moves and when, and seek(t) draws it
// as it is at t seconds. Nothing depends on real time, so render.mjs can ask
// for one frame after the other and always gets the same video.

const tracks = new Map(); // element → property → its moves
const drawers = []; // functions that draw the rest for a time

export const find = (s, from = document) => from.querySelector(s);
export const all = (s) => (typeof s === 'string' ? [...document.querySelectorAll(s)] : [s].flat());

const clamp = (n) => Math.min(1, Math.max(0, n));

export const ease = {
  linear: (p) => p,
  out: (p) => 1 - (1 - p) ** 4,
  inOut: (p) => (p < 0.5 ? 8 * p ** 4 : 1 - (-2 * p + 2) ** 4 / 2),
  // A little too far, and back.
  back: (p) => 1 + 2.4 * (p - 1) ** 3 + 1.4 * (p - 1) ** 2,
};

const units = { width: 'px', height: 'px', 'font-size': 'px' };

// move changes properties of the elements from one value to another, from at
// and for some seconds: move('.card', 1, .6, { y: [40, 0], opacity: [0, 1] }).
// gap starts each next element that many seconds later. x, y, scale, rotate
// and blur are transforms; others are the CSS property or variable of that name.
export function move(target, at, seconds, props, { by = ease.out, gap = 0 } = {}) {
  all(target).forEach((el, i) => {
    const mine = tracks.get(el) ?? tracks.set(el, new Map()).get(el);
    for (const [prop, [from, to]] of Object.entries(props)) {
      const moves = mine.get(prop) ?? mine.set(prop, []).get(prop);
      moves.push({ at: at + i * gap, seconds, from, to, by });
      moves.sort((a, b) => a.at - b.at);
    }
  });
}

// Two moves that most scenes use.
export const enter = (target, at, options = {}) =>
  move(target, at, options.seconds ?? 0.6, { y: [options.y ?? 40, 0], opacity: [0, 1] }, options);
export const leave = (target, at, options = {}) =>
  move(target, at, options.seconds ?? 0.35, { opacity: [1, 0] }, { by: ease.linear, ...options });

// between puts a class on the elements from one time to another.
export function between(target, name, from, to = Infinity) {
  drawers.push((t) => all(target).forEach((el) => el.classList.toggle(name, t >= from && t < to)));
}

// each draws something of your own for every time.
export const each = (draw) => drawers.push(draw);

// type writes the text of an element, letter by letter, and gives the time it
// is done. The space for all of it is there from the start.
export function type(target, at, { speed = 26 } = {}) {
  const [el] = all(target);
  const letters = [...el.textContent];
  const [shown, rest] = [document.createElement('span'), document.createElement('span')];
  const cursor = document.createElement('i');
  cursor.className = 'cursor';
  rest.style.visibility = 'hidden';
  el.replaceChildren(shown, cursor, rest);

  const done = at + letters.length / speed;
  drawers.push((t) => {
    const n = Math.floor(clamp((t - at) / (done - at)) * letters.length);
    shown.textContent = letters.slice(0, n).join('');
    rest.textContent = letters.slice(n).join('');
    cursor.hidden = t < at - 0.6 || t > done + 0.5;
  });
  return done;
}

// lines shows the lines of a terminal at their times: [seconds, html]. A line
// that starts with "$ " is typed. A line takes no space before its time.
export function lines(target, list) {
  const [box] = all(target);
  for (const [at, html] of list) {
    const line = document.createElement('div');
    line.className = 'line';
    if (html.startsWith('$ ')) {
      line.innerHTML = '<span class="g">$</span> <span class="cmd"></span>';
      find('.cmd', line).textContent = html.slice(2);
      type(find('.cmd', line), at + 0.15);
    } else {
      line.innerHTML = html || '&nbsp;';
    }
    box.append(line);
    drawers.push((t) => (line.hidden = t < at));
  }
}

// swap shows one element of a list at a time: [seconds, selector].
export function swap(list) {
  list.forEach(([at, target], i) => {
    const next = list[i + 1]?.[0] ?? Infinity;
    drawers.push((t) =>
      all(target).forEach((el) => {
        el.style.visibility = (i === 0 || t >= at) && t < next ? 'visible' : 'hidden';
      }),
    );
  });
}

// phones puts the status bar and the home bar on the phones of a scene.
export function phones() {
  all('.phone .scr').forEach((screen) => {
    screen.insertAdjacentHTML(
      'beforeend',
      `<div class="status"><span class="time">9:41</span><svg viewBox="0 0 74 20" fill="none" stroke="currentColor">
        <path stroke-width="4" d="M2 17v-5m6 5V9m6 8V6m6 11V3"/>
        <path stroke-width="2.6" d="M25 8.5a14 14 0 0 1 18 0m-14.6 4a8.5 8.5 0 0 1 11.2 0"/><circle cx="34" cy="16" r="1.6" fill="currentColor" stroke="none"/>
        <rect x="48" y="4" width="22" height="12" rx="3.5" stroke-width="1.3" opacity=".5"/><rect x="50" y="6" width="18" height="8" rx="1.8" fill="currentColor" stroke="none"/><path stroke-width="2" opacity=".5" d="M72.5 8v4"/>
      </svg></div><div class="home"></div>`,
    );
  });
}

// tap is a finger on a place at a time. The place is in % of what .tap is in.
export function tap(target, at) {
  move(target, at - 0.45, 0.3, { opacity: [0, 1], scale: [1.5, 1] });
  move(target, at - 0.05, 0.12, { scale: [1, 0.72] });
  move(target, at + 0.12, 0.25, { opacity: [1, 0], scale: [0.72, 1.15] });
}

function valueAt(moves, t) {
  const now = moves.findLast((m) => m.at <= t) ?? moves[0];
  return now.from + (now.to - now.from) * now.by(clamp((t - now.at) / now.seconds));
}

export function seek(t) {
  for (const [el, props] of tracks) {
    const now = Object.fromEntries([...props].map(([prop, moves]) => [prop, valueAt(moves, t)]));
    const { x, y, rotate, ...rest } = now;
    if (x !== undefined || y !== undefined) {
      el.style.translate = `${x ?? 0}px ${y ?? 0}px`;
    }
    if (rotate !== undefined) {
      el.style.rotate = `${rotate}deg`;
    }
    for (const [prop, value] of Object.entries(rest)) {
      el.style.setProperty(prop, `${value}${units[prop] ?? ''}`);
    }
  }
  drawers.forEach((draw) => draw(t));

  // CSS animations follow the same clock: a lamp that blinks, a cursor.
  for (const animation of document.getAnimations()) {
    animation.pause();
    animation.currentTime = t * 1000;
  }
}

// The end of each video: the name, what it is and where to find it.
export function end(at, line = 'You decide what ships.') {
  document.body.insertAdjacentHTML(
    'beforeend',
    `<div class="end board"><img src="/site/icon.svg" alt=""><b>Hagos</b><p>${line}</p><span>hagos.dev</span></div>`,
  );
  move('.end', at, 0.55, { '--open': [0, 100] }, { by: ease.inOut });
  move('.end > *', at + 0.25, 0.6, { y: [36, 0], opacity: [0, 1] }, { gap: 0.09 });
}

// start hands the scene over to render.mjs.
export function start(seconds) {
  window.scene = { seconds, seek };
  seek(0);
}
