import { between, each, ease, enter, find, leave, lines, move, start, swap, tap } from '/social/stage/stage.js';
import { openTerminal } from './console.js';
import { planetarium } from './globe.js';

const { goal, jobs, repos } = window.facts;
const smooth = { by: ease.inOut };
const linear = { by: ease.linear };

// Move a device so a point on its screen is at (x, y) in the frame.
function camera(selector, inset) {
  let last;
  return (at, duration, scale, u, v, x, y) => {
    const to = { x: x - (u + inset) * scale, y: y - (v + inset) * scale, scale };
    last ??= to;
    move(selector, at, duration, { x: [last.x, to.x], y: [last.y, to.y], scale: [last.scale, scale] }, smooth);
    last = to;
  };
}

function touch(screen, x, y, at) {
  const finger = document.createElement('i');
  finger.className = 'tap';
  finger.style.cssText = `left: ${x}px; top: ${y}px`;
  find(screen).append(finger);
  tap(finger, at);
}

function shots(screen, list) {
  swap(list.map(([at, name]) => {
    const img = Object.assign(new Image(), { src: '/shot/' + name });
    find(screen).prepend(img);
    return [at, img];
  }));
}

// Use the same Herdr window and menu bar as the site. Read just the
// elements we need out of an inert template, without running the page.
function herdr(site, target, { title, tabs, path }) {
  const win = find('#screens .win', site).cloneNode(true);
  find('.bar .t', win).textContent = title;
  find('.tabs', win).innerHTML = tabs.map((tab) => `<span>${tab}</span>`).join('') + `<span class="path">${path}</span>`;
  find('.tabs span', win).classList.add('on');
  const side = find('.side', win);
  side.removeAttribute('id');
  side.replaceChildren(find('.h', side));
  find('.term', win).removeAttribute('id');
  find(target).append(win);
  return win;
}

function terminal(site) {
  const win = herdr(site, '#shell', { title: 'herdr', tabs: ['shell'], path: '~/dev' });
  find('.side', win).insertAdjacentHTML('beforeend', `
    <div class="ws"><span class="d"></span>main</div>
    <div class="ws on"><span class="d working"></span>orbit</div>`);
  lines(find('.term', win), [
    [4.1, '$ hagos ws -b orbit --repos ' + repos.join(',') + ' \\'],
    [6.2, '$   "' + goal + '"'],
    [8.75, ''],
    [8.75, 'Workstream <span class="c-y">orbit</span>: ' + goal],
    [8.86, '  <span class="c-d">repos</span>      ' + repos.join(', ')],
    [9, 'The lead writes a plan first and starts nothing before you say go: to the lead, or with hagos workstream go orbit'],
  ]);
  find('.line:nth-child(2) .g').textContent = '>';
  enter('#shell .ws.on', 8.75, { y: -10 });
  enter('#shell .win', 4, { y: 70 });
}

function agent(site) {
  const oslo = jobs.at(-1);
  const win = herdr(site, '#console', {
    title: 'herdr — ' + oslo.repo,
    tabs: ['codex', 'shell', 'diff'],
    path: oslo.repo + '/.worktrees/' + oslo.name,
  });
  const side = find('.side', win);
  side.insertAdjacentHTML('beforeend', '<div class="ws"><span class="d"></span>orbit</div>');
  for (const job of jobs.filter((job) => !job.machine)) {
    side.insertAdjacentHTML('beforeend', `
      <div class="ws ${job === oslo ? 'on' : ''}">
        <span class="d done"></span>${job.name}<span class="pr">#${job.pr}</span>
      </div>`);
  }
  find('.term', win).replaceWith(find('#emulator'));
  return openTerminal(oslo.pr, window.facts.terminal.time);
}

function routes() {
  const links = find('#links');
  for (const [i, job] of jobs.entries()) {
    const y = 259 + i * 118;
    const at = 16.05 + i * 0.36;
    const curve = `M318 485 C475 485 412 ${y} 590 ${y}`;
    links.insertAdjacentHTML('beforeend', `
      <path d="${curve}" stroke="#354559"/>
      <path d="${curve}" stroke="#ffb000" pathLength="1" stroke-dasharray="1"/>
      <circle cx="590" cy="${y}" r="9" fill="#ffb000"/>`);
    move(links.lastElementChild.previousElementSibling, at, 0.7, { 'stroke-dashoffset': [1, 0] }, smooth);
    enter(links.lastElementChild, at + 0.48, { y: 0 });
    find('#staff').insertAdjacentHTML('beforeend', `
      <div class="job">
        <img src="/site/vendors/${i % 2 ? 'claude' : 'codex'}.svg">
        <div><b>${job.task}</b><small>${job.repo}/.worktrees/<b>${job.name}</b></small></div>
        <span><svg><use href="#i-${job.machine ? 'server' : 'laptop'}"/></svg>${job.machine || 'This Mac'}</span>
      </div>`);
  }
  enter('.lead-agent', 16.1);
  enter('.job', 16.44, { y: 20, gap: 0.36 });
}

// The open workstream card follows mac/Sources/Hagos/WorkstreamView.swift.
function menu(site) {
  find('#desk').append(find('#mac .desktop', site));
  find('#i-mark circle').setAttribute('fill', '#ffb000');
  find('.mac-panel header small').innerHTML = '<span class="busy">5 working</span>';
  find('.machines .tile:last-child small').firstChild.data = '3 agents';
  const panel = find('.mac-panel');
  panel.replaceChildren(find('header', panel), find('.label', panel), find('.machines', panel), find('.panel-foot', panel));
  find('.panel-foot').insertAdjacentHTML('beforebegin', `
    <div class="label">Workstreams</div>
    <div class="stream tile">
      <b class="row">orbit <span class="tag">active</span><span class="chevron">›</span></b>
      <small>${goal}</small><small>0 of 5 done</small>
      <div class="workers">
        <div class="agent"><i class="lamp"></i><b>orbit</b><span class="tag">lead</span></div>
        ${jobs.map(({ name, repo, machine, task }) => `
          <div class="agent"><i class="lamp amber"></i>
            <div><b class="row">${name}<span class="tag">${repo}</span>
            ${machine ? '<span class="tag"><svg><use href="#i-server"/></svg>' + machine + '</span>' : ''}</b>
            <small>${task}</small></div><small>1m ago</small>
          </div>`).join('')}
      </div>
    </div>`);
  between('.menubar', 'clicked', 20.63);
  move('#pointer', 20, 0.6, { x: [1390, 1006], y: [344, 26] }, smooth);
  enter(panel, 20.63, { y: -16, seconds: 0.4 });
  move('#pointer', 21.3, 0.62, { x: [1006, 1424], y: [26, 414] }, smooth);
  between('.stream', 'open', 22);
  enter('.workers', 22, { seconds: 0.35, y: -12 });
  move('.desktop', 22.17, 0.7, { y: [0, -101] }, smooth);
  move('#pointer', 22.17, 0.7, { y: [414, 232] }, smooth);
  move('#pointer', 23.16, 0.86, { x: [1424, 1060], y: [232, 721] }, smooth);
  between('.workers .agent:last-child', 'selected', 23.9);
  move('#pointer', 24.1, 0.12, { scale: [1, 0.74] });
  move('#pointer', 24.22, 0.15, { scale: [0.74, 1] });
}

function iphone() {
  shots('.scr', [[10, 'plan'], [14.13, 'go']]);
  const look = camera('.handset', 11);
  look(10, 0.1, 0.94, 196, 426, 1140, 454);
  enter('#approve .copyline', 10);
  look(11.35, 0.86, 1.97, 196, 575, 1110, 440);
  touch('.scr', 324, 704, 14.05);
  look(14.1, 0.55, 1.97, 196, 680, 1110, 471);
  touch('.scr', 30, 773, 15.62);
}

function ipad() {
  find('#four label').textContent = 'iPad · PR #' + jobs.at(-1).pr;
  shots('.glass', [[30, 'pr'], [31.91, 'diff'], [34.3, 'pr'], [35.48, 'ask'], [37.14, 'merged']]);
  swap([[30, '#four'], [31.91, '#check'], [34.3, '#merge'], [37.14, '#merged']]);
  const look = camera('.pad', 22);
  look(30, 0.1, 0.86, 566, 0, 800, 203);
  enter('#review', 30, { y: 60 });

  touch('.glass', 1000, 52, 31.83);
  look(31.91, 0.58, 2.02, 646, 0, 800, 227);
  touch('.glass', 354, 52, 34.2);

  look(34.3, 0.38, 1.85, 726, 0, 800, 227);
  touch('.glass', 727, 254, 35.4);
  look(35.48, 0.53, 2.05, 567, 372, 800, 521);
  leave('#merge', 35.48, { seconds: 0.12 });
  touch('.glass', 475, 393, 37.05);
  look(37.14, 0.53, 1.75, 567, 0, 800, 232);
  enter('#merged', 37.68);
  leave('#review', 39.22, { seconds: 0.55 });
}

async function scene() {
  const draw = await planetarium(find('canvas'));
  each((t) => {
    if (t < 4 || t >= 48) draw(t, 1230, 524, 466, -15, 29);
    else if (t >= 40) {
      const p = Math.min((t - 40) / 5, 1);
      draw(t, 1070, 460, 330 + 85 * p, -82 + 90 * ease.out(p), 12 + 26 * p);
    }
  });

  const source = document.createElement('template');
  source.innerHTML = await (await fetch('/site/index.html')).text();
  const site = source.content;
  document.head.prepend(find('style', site));
  document.body.prepend(find('svg', site));
  let drawTerminal;
  if (!location.search) {
    terminal(site);
    drawTerminal = await agent(site);
    iphone();
    routes();
    menu(site);
    ipad();
  }

  enter('#opening h1 em', 0.65);
  const cuts = [[0, '#opening'], [4, '#shell'], [10, '#approve'], [16, '#team'], [20, '#desk'],
    [24.5, '#console'], [30, '#review'],
    [40, '#tracker'], [46, '#outro'], [48, '#cover']];
  each((t) => {
    for (const [i, [at, id]] of cuts.entries()) {
      find(id).hidden = t < at || t >= (cuts[i + 1]?.[0] ?? Infinity);
    }
    find('canvas').hidden = t >= 4 && t < 40;
  });
  move('#tracker i', 40, 6, { x: [0, 428] }, linear);
  enter('#tracker', 40, { y: 16, seconds: 1 });
  enter('#outro > *', 46, { y: 22, gap: 0.14 });
  await Promise.all([...document.images].map((img) => img.decode()));
  start(48);
  const { seek } = window.scene;
  window.scene.seek = async (t) => {
    seek(t);
    if (!find('#console').hidden) await drawTerminal(t);
  };
}

window.ready = scene();
