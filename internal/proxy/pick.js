// Hagos element picker. The Hagos proxy adds this script to the pages of a
// worktree's app (internal/proxy/pick.go). Click the button (or press
// Alt+Shift+P), click an element, write a note; the notes collect in a tray,
// and Send gives them to the agent in the worktree.
//
// It builds its UI with DOM calls and a constructed style sheet, not
// innerHTML or <style>, so a strict CSP or Trusted Types do not stop it.
(() => {
  'use strict';
  if (window.top !== window || window.__hagosPick) return;
  window.__hagosPick = true;

  // The proxy's token, which a send carries back (pick.go).
  const TOKEN = (document.currentScript && document.currentScript.getAttribute('data-hagos-pick')) || '';
  const KEY = 'hagos-pick-notes';
  const ENDPOINT = '/__hagos/pick';
  let notes = load();
  let picking = false;
  let picked = null; // the element a note is being written for
  let busy = false;

  const host = document.createElement('hagos-pick');
  host.style.setProperty('all', 'initial');
  const root = host.attachShadow({ mode: 'open' });
  const sheet = new CSSStyleSheet();
  sheet.replaceSync(`
    * { box-sizing: border-box; font: 13px/1.4 -apple-system, system-ui, sans-serif; color: #1f2328; }
    .outline { position: fixed; pointer-events: none; border: 2px solid #8250df; background: rgba(130, 80, 223, .12);
      border-radius: 3px; z-index: 2147483646; display: none; }
    .label { position: absolute; left: -2px; top: -22px; background: #8250df; color: #fff; font-size: 11px;
      padding: 1px 6px; border-radius: 3px; white-space: nowrap; max-width: 60vw; overflow: hidden; text-overflow: ellipsis; }
    .bar { position: fixed; right: 12px; bottom: 12px; z-index: 2147483647; display: flex; flex-direction: column;
      align-items: flex-end; gap: 8px; max-width: min(360px, calc(100vw - 24px)); }
    .panel { background: #fff; border: 1px solid #d0d7de; border-radius: 8px; box-shadow: 0 4px 16px rgba(0,0,0,.15);
      padding: 10px; width: 100%; }
    .fab { width: 32px; height: 32px; border-radius: 16px; border: 1px solid #d0d7de; background: #fff; cursor: pointer;
      box-shadow: 0 2px 8px rgba(0,0,0,.15); opacity: .7; display: flex; align-items: center; justify-content: center;
      font-weight: 600; color: #8250df; padding: 0; }
    .fab * { color: inherit; font-weight: 600; }
    .fab:hover, .fab.on { opacity: 1; }
    .fab.on { background: #8250df; color: #fff; border-color: #8250df; }
    .count { font-size: 12px; color: inherit; }
    ol { margin: 0 0 8px; padding-left: 20px; max-height: 40vh; overflow: auto; }
    li { margin: 2px 0; }
    li span.what { color: #656d76; }
    li button { border: 0; background: none; cursor: pointer; color: #656d76; padding: 0 4px; }
    .row { display: flex; gap: 6px; justify-content: flex-end; flex-wrap: wrap; }
    button.b { border: 1px solid #d0d7de; background: #f6f8fa; border-radius: 6px; padding: 4px 10px; cursor: pointer; }
    button.b.main { background: #8250df; border-color: #8250df; color: #fff; }
    button.b:disabled { opacity: .5; cursor: default; }
    .form { position: fixed; z-index: 2147483647; width: min(320px, calc(100vw - 16px)); display: none; }
    textarea { width: 100%; min-height: 70px; resize: vertical; border: 1px solid #d0d7de; border-radius: 6px;
      padding: 6px; margin: 6px 0; font: inherit; }
    .msg { font-size: 12px; }
    .msg.err { color: #cf222e; }
    .hint { color: #656d76; font-size: 11px; }
  `);
  root.adoptedStyleSheets = [sheet];

  const el = (tag, attrs = {}, ...kids) => {
    const e = document.createElement(tag);
    for (const [k, v] of Object.entries(attrs)) {
      if (k === 'on') for (const [ev, f] of Object.entries(v)) e.addEventListener(ev, f);
      else if (k === 'class') e.className = v;
      else e.setAttribute(k, v);
    }
    for (const k of kids) e.append(k);
    return e;
  };

  const outline = el('div', { class: 'outline' });
  const outlineLabel = el('div', { class: 'label' });
  outline.append(outlineLabel);
  const fab = el('button', { class: 'fab', title: 'Pick an element and write a note for the agent (Alt+Shift+P)',
    'aria-label': 'Pick an element for the agent', on: { click: () => (picking ? stopPicking() : startPicking()) } });
  const tray = el('div', { class: 'panel' });
  const msg = el('div', { class: 'msg' });
  const bar = el('div', { class: 'bar' }, tray, fab);
  const textarea = el('textarea', { placeholder: 'What should change? ("too close to the title, should be blue")' });
  const formWhat = el('div', { class: 'hint' });
  const addBtn = el('button', { class: 'b main', on: { click: addNote } }, 'Add note');
  const form = el('div', { class: 'panel form' }, formWhat, textarea,
    el('div', { class: 'row' }, el('button', { class: 'b', on: { click: closeForm } }, 'Cancel'), addBtn),
    el('div', { class: 'hint' }, '⌘/Ctrl+Enter adds, Esc cancels'));
  textarea.addEventListener('keydown', (e) => {
    if (e.key === 'Enter' && (e.metaKey || e.ctrlKey)) { e.preventDefault(); addNote(); }
    if (e.key === 'Escape') { e.preventDefault(); closeForm(); }
  });
  root.append(outline, form, bar);

  // In <body>, where React's hydration allows what extensions add. An app
  // that swaps the body (Turbo, htmx boosts) or renders it again gets it back.
  const mount = () => { if (!host.isConnected) (document.body || document.documentElement).append(host); };
  mount();
  new MutationObserver(mount).observe(document.documentElement, { childList: true, subtree: true });
  render();

  function load() {
    try { return JSON.parse(sessionStorage.getItem(KEY) || '[]'); } catch { return []; }
  }
  function save() {
    try { sessionStorage.setItem(KEY, JSON.stringify(notes)); } catch { /* full or blocked: keep them in memory */ }
  }

  function render() {
    fab.replaceChildren(notes.length ? el('span', { class: 'count' }, String(notes.length)) : '◎');
    fab.classList.toggle('on', picking);
    tray.replaceChildren();
    if (!notes.length && !msg.textContent) { tray.style.display = 'none'; return; }
    tray.style.display = '';
    if (notes.length) {
      const list = el('ol');
      notes.forEach((n, i) => list.append(el('li', {},
        el('span', { class: 'what' }, n.tag + ' '), n.note.length > 80 ? n.note.slice(0, 80) + '…' : n.note,
        el('button', { title: 'Remove this note', 'aria-label': 'Remove this note',
          on: { click: () => { notes.splice(i, 1); save(); render(); } } }, '×'))));
      tray.append(list, el('div', { class: 'row' },
        el('button', { class: 'b', on: { click: startPicking } }, 'Pick more'),
        el('button', { class: 'b main', on: { click: send }, ...(busy ? { disabled: '' } : {}) },
          busy ? 'Sending…' : 'Send to the agent')));
    }
    tray.append(msg);
  }

  function say(text, err) {
    msg.textContent = text;
    msg.className = 'msg' + (err ? ' err' : '');
    render();
  }

  function ours(e) { return e.composedPath().includes(host); }

  function startPicking() {
    closeForm();
    picking = true;
    say('Click the element you want to write about. Esc stops.');
    render();
  }
  function stopPicking() {
    picking = false;
    outline.style.display = 'none';
    if (msg.textContent.startsWith('Click the element')) say('');
    render();
  }

  function show(target) {
    const r = target.getBoundingClientRect();
    Object.assign(outline.style, { display: 'block', left: r.left - 2 + 'px', top: r.top - 2 + 'px',
      width: r.width + 4 + 'px', height: r.height + 4 + 'px' });
    outlineLabel.textContent = tagOf(target) + '  ' + Math.round(r.width) + '×' + Math.round(r.height);
  }

  // While picking, the page gets no clicks or presses: they pick.
  const block = (e) => { if (picking && !ours(e)) { e.stopPropagation(); if (e.cancelable && !e.type.startsWith('touch')) e.preventDefault(); } };
  for (const type of ['pointerdown', 'pointerup', 'mousedown', 'mouseup', 'touchstart', 'touchend', 'dblclick', 'contextmenu']) {
    window.addEventListener(type, block, true);
  }
  window.addEventListener('mousemove', (e) => {
    if (picking && !ours(e) && e.target instanceof Element) show(e.target);
  }, true);
  window.addEventListener('click', (e) => {
    if (!picking || ours(e)) return;
    e.preventDefault();
    e.stopPropagation();
    if (e.target instanceof Element) openForm(e.target);
  }, true);
  window.addEventListener('keydown', (e) => {
    if (e.altKey && e.shiftKey && e.code === 'KeyP') {
      e.preventDefault();
      picking ? stopPicking() : startPicking();
    } else if (e.key === 'Escape' && picking) {
      e.preventDefault();
      stopPicking();
    }
  }, true);
  const follow = () => { if (picked) { show(picked); place(); } };
  window.addEventListener('scroll', follow, true);
  window.addEventListener('resize', follow);

  function openForm(target) {
    picking = false;
    picked = target;
    say('');
    show(target);
    formWhat.textContent = tagOf(target);
    textarea.value = '';
    form.style.display = 'block';
    place();
    textarea.focus();
  }
  // The form goes below the element, else above, inside the window.
  function place() {
    const r = picked.getBoundingClientRect();
    const h = form.offsetHeight || 160;
    const w = form.offsetWidth || 320;
    let top = r.bottom + 8;
    if (top + h > innerHeight - 8) top = r.top - h - 28; // above the outline's label
    form.style.top = Math.max(8, Math.min(top, innerHeight - h - 8)) + 'px';
    form.style.left = Math.max(8, Math.min(r.left, innerWidth - w - 8)) + 'px';
  }
  function closeForm() {
    picked = null;
    form.style.display = 'none';
    outline.style.display = 'none';
    render();
  }

  function addNote() {
    const text = textarea.value.trim();
    if (!text) { textarea.focus(); return; }
    notes.push({ note: text, tag: tagOf(picked), ...describe(picked) });
    save();
    closeForm();
  }

  async function send() {
    if (busy || !notes.length) return;
    busy = true;
    say('');
    try {
      const res = await fetch(ENDPOINT, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json', 'X-Hagos-Pick': TOKEN },
        body: JSON.stringify({ notes: notes.map(({ tag, ...n }) => n), width: innerWidth, height: innerHeight,
          scale: devicePixelRatio || 1 }),
      });
      const text = await res.text();
      if (!res.ok) throw new Error(text.trim() || res.statusText);
      notes = [];
      save();
      let m = 'Sent.';
      try { m = JSON.parse(text).message || m; } catch { /* keep "Sent." */ }
      busy = false;
      say(m);
      setTimeout(() => { if (msg.textContent === m) say(''); }, 6000);
    } catch (err) {
      busy = false;
      say(String(err.message || err), true);
    }
  }

  function tagOf(e) {
    let s = e.tagName.toLowerCase();
    if (e.id) s += '#' + e.id;
    else if (typeof e.className === 'string' && e.className.trim()) s += '.' + e.className.trim().split(/\s+/).slice(0, 2).join('.');
    return s.length > 60 ? s.slice(0, 60) + '…' : s;
  }

  // describe is what the agent gets about an element.
  function describe(e) {
    const r = e.getBoundingClientRect();
    const cs = getComputedStyle(e);
    const four = (p, s = '') => [`${p}-top${s}`, `${p}-right${s}`, `${p}-bottom${s}`, `${p}-left${s}`]
      .map((x) => cs.getPropertyValue(x)).join(' ');
    const styles = {
      size: `${Math.round(r.width)}×${Math.round(r.height)}`,
      display: cs.display,
      position: cs.position,
      margin: four('margin'),
      padding: four('padding'),
      border: `${cs.borderTopWidth} ${cs.borderTopStyle} ${cs.borderTopColor}`,
      'border-radius': cs.borderRadius,
      color: cs.color,
      'background-color': cs.backgroundColor,
      'font-family': cs.fontFamily,
      'font-size': cs.fontSize,
      'font-weight': cs.fontWeight,
      'line-height': cs.lineHeight,
      'text-align': cs.textAlign,
    };
    if (cs.display.includes('flex') || cs.display.includes('grid')) styles.gap = cs.gap;
    return { url: location.href, selector: selectorOf(e), html: shortHTML(e), styles, source: sourceOf(e) };
  }

  function shortHTML(e) {
    const s = e.outerHTML;
    if (s.length <= 1500) return s;
    const open = s.slice(0, s.indexOf('>') + 1).slice(0, 600);
    const text = (e.textContent || '').replace(/\s+/g, ' ').trim().slice(0, 300);
    const tag = e.tagName.toLowerCase();
    return `${open}\n  … (${e.children.length} child elements; text: ${text})\n</${tag}>`;
  }

  // selectorOf is a CSS selector that finds only e: from the nearest
  // ancestor with a unique id or data-testid, then tag names with
  // :nth-of-type where needed.
  function selectorOf(e) {
    const parts = [];
    const unique = (s) => { try { return document.querySelectorAll(s).length === 1; } catch { return false; } };
    for (let x = e; x && x.nodeType === 1 && x !== document.documentElement; x = x.parentElement) {
      if (x.id && unique('#' + CSS.escape(x.id))) { parts.unshift('#' + CSS.escape(x.id)); break; }
      const tid = x.getAttribute('data-testid');
      const tag = x.tagName.toLowerCase();
      if (tid && unique(`${tag}[data-testid="${CSS.escape(tid)}"]`)) { parts.unshift(`${tag}[data-testid="${CSS.escape(tid)}"]`); break; }
      let part = tag;
      const parent = x.parentElement;
      if (parent) {
        const same = Array.from(parent.children).filter((c) => c.tagName === x.tagName);
        if (same.length > 1) part += `:nth-of-type(${same.indexOf(x) + 1})`;
      }
      parts.unshift(part);
    }
    return parts.join(' > ');
  }

  // sourceOf is the file and line of e, when the app's dev build tells:
  // react-dev-inspector, vite-plugin-vue-inspector, code-inspector-plugin,
  // React 18 and older (_debugSource), else the Vue component's file.
  function sourceOf(e) {
    let vueFile = '';
    for (let x = e, i = 0; x && x.nodeType === 1 && i < 15; x = x.parentElement, i++) {
      const v = x.getAttribute('data-v-inspector') || x.getAttribute('data-insp-path');
      if (v) return v;
      const rel = x.getAttribute('data-inspector-relative-path');
      if (rel) return rel + ':' + (x.getAttribute('data-inspector-line') || '?');
      try {
        const key = Object.keys(x).find((k) => k.startsWith('__reactFiber$'));
        if (key) {
          for (let f = x[key]; f; f = f.return) {
            if (f._debugSource && f._debugSource.fileName) return `${f._debugSource.fileName}:${f._debugSource.lineNumber}`;
          }
        }
        if (!vueFile && x.__vueParentComponent && x.__vueParentComponent.type) vueFile = x.__vueParentComponent.type.__file || '';
      } catch { /* not ours to read */ }
    }
    return vueFile;
  }
})();
