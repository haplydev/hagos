// The page to post from (out/index.html): each picture or video with its
// texts, and a button to copy each. It works as a file on your Mac, and also
// as an artifact on claude.ai, so you can post from your phone.
import { fileOf, textOf } from './posts.mjs';

const escape = (text) =>
  text.replace(/[&<>"]/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;' })[c]);

function part(post, facts, name, title) {
  const text = textOf(post, facts, name);
  const id = `${post.name}-${name}`;

  return `<div class="part ${name}">
      <h4 id="${id}-title">${title}</h4>
      <p id="${id}">${escape(text)}</p>
      <button type="button" data-copy="${id}" aria-describedby="${id}-title">Copy</button>
    </div>`;
}

function section(post, facts) {
  const file = fileOf(post);
  const alt = escape(textOf(post, facts, 'alt'));
  const media = post.video
    ? `<video src="${file}#t=0.01" controls muted loop playsinline preload="metadata" aria-label="${alt}"></video>`
    : `<img src="${file}" alt="${alt}" loading="lazy" width="1080" height="1350">`;

  return `<article id="${post.name}">
    <div class="media">${media}</div>
    <div class="texts">
      <header>
        <h3>${escape(post.title)}</h3>
        <label><input type="checkbox" id="posted-${post.name}"> Posted</label>
      </header>
      ${part(post, facts, 'text', 'Post')}
      ${post.details ? part(post, facts, 'details', 'Details: one long post, or a thread with one post for each paragraph') : ''}
      ${part(post, facts, 'reply', post.details ? 'Last reply' : 'First reply')}
      ${part(post, facts, 'alt', 'Alt text')}
      <a class="save" href="${file}" download="${file}">Save the ${post.video ? 'video' : 'picture'}</a>
    </div>
  </article>`;
}

export function gallery(posts, facts) {
  const videos = posts.filter((p) => p.video).length;
  const groups = [
    ['One feature in detail', posts.filter((p) => p.details)],
    ['Short posts', posts.filter((p) => !p.details)],
  ];

  return `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Hagos posts</title>
<meta name="claude:search" content="A kit of ready social media posts about Hagos, the tool that runs coding agents: short videos and pictures, each with a post text, a first reply and an alt text. You copy the texts, save the file and tick off what is posted. Also called a content calendar or social media kit.">
<style>
@font-face { font-family: "Schibsted Grotesk"; font-weight: 400 900; src: url("schibsted-grotesk-latin-wght-normal.woff2") format("woff2"); }
:root { color-scheme: light dark; --bg: light-dark(#f3f0ea, #13171d); --card: light-dark(#fdfcf9, #1b2028); --ink: light-dark(#15181e, #e9edf2); --soft: light-dark(#4a4f59, #b4bcc7); --rule: light-dark(#d8d1c4, #2a313b); --accent: light-dark(#a83f09, #ffb000); }
:root[data-theme=light] { color-scheme: light; }
:root[data-theme=dark] { color-scheme: dark; }
* { box-sizing: border-box; min-width: 0; }
body { margin: 0; background: var(--bg); color: var(--ink); font: 17px/1.5 "Schibsted Grotesk", system-ui, sans-serif; letter-spacing: -.01em; }
.top { padding: 40px 0 36px; background: #c44910; color: #fff; }
.wrap { max-width: 1080px; margin: 0 auto; padding: 0 20px; }
h1 { margin: 0; font-size: clamp(40px, 8vw, 68px); line-height: 1; letter-spacing: -.045em; }
.top p { max-width: 56ch; margin: 14px 0 0; font-size: 18px; }
.group { padding-top: 48px; font-size: 40px; }
article { display: grid; grid-template-columns: minmax(0, 420px) minmax(0, 1fr); gap: 40px; padding: 48px 0; border-bottom: 1px solid var(--rule); }
.media :is(img, video) { display: block; width: 100%; height: auto; aspect-ratio: 4 / 5; border-radius: 12px; background: #13171d; }
article header { display: flex; align-items: center; justify-content: space-between; gap: 16px; }
h2, h3 { margin: 0; font-size: 30px; line-height: 1.15; letter-spacing: -.035em; }
label { display: flex; align-items: center; gap: 10px; min-height: 44px; cursor: pointer; white-space: nowrap; }
input { width: 22px; height: 22px; accent-color: #c44910; }
.part { display: grid; grid-template-columns: minmax(0, 1fr) auto; gap: 4px 20px; margin-top: 18px; }
h4 { margin: 0; align-self: center; font-size: 15px; font-weight: 600; color: var(--soft); }
.part p { grid-column: 1 / -1; margin: 0; white-space: pre-wrap; overflow-wrap: anywhere; }
.text p { padding: 18px 20px; border-radius: 12px; border: 1px solid var(--rule); background: var(--card); font-size: 19px; }
.alt p { font-size: 15px; color: var(--soft); }
.part button { grid-area: 1 / 2; }
button, .save { min-height: 44px; padding: 0 16px; border: 1px solid var(--rule); border-radius: 8px; background: none; color: var(--accent); font: 600 15px/42px "Schibsted Grotesk", system-ui, sans-serif; cursor: pointer; }
:is(button, .save):hover { border-color: currentColor; }
:focus-visible { outline: 3px solid var(--accent); outline-offset: 2px; }
.save { display: inline-block; margin-top: 22px; background: #c44910; border-color: #c44910; color: #fff; text-decoration: none; }
[hidden] { display: none !important; }
.done .media { opacity: .35; }
@media (max-width: 760px) { article { grid-template-columns: minmax(0, 1fr); gap: 22px; padding: 32px 0; } }
</style>
</head>
<body>
<div class="top"><div class="wrap">
  <h1>Hagos posts</h1>
  <p>${videos} videos and ${posts.length - videos} pictures, one feature in each. Save the file, copy the text, and put the link in a reply. The short posts are in the order to post them.</p>
</div></div>
<main class="wrap">
  ${groups
    .filter(([, group]) => group.length)
    .map(([title, group]) => `<h2 class="group">${title}</h2>\n  ${group.map((post) => section(post, facts)).join('\n  ')}`)
    .join('\n  ')}
</main>
<script>
{
  const say = (el, text) => {
    const before = el.dataset.label ??= el.textContent;
    el.textContent = text;
    setTimeout(() => (el.textContent = before), 1600);
  };

  for (const button of document.querySelectorAll('[data-copy]')) {
    button.addEventListener('click', async () => {
      const text = document.getElementById(button.dataset.copy);
      try {
        await navigator.clipboard.writeText(text.textContent);
        say(button, 'Copied');
      } catch {
        getSelection().selectAllChildren(text);
        say(button, 'Selected');
      }
    });
  }

  // Which ones are posted is kept in this browser only.
  for (const box of document.querySelectorAll('[type=checkbox]')) {
    const show = () => box.closest('article').classList.toggle('done', box.checked);
    try {
      box.checked = localStorage.getItem(box.id) === 'yes';
    } catch {}
    show();
    box.addEventListener('change', () => {
      show();
      try {
        localStorage.setItem(box.id, box.checked ? 'yes' : 'no');
      } catch {}
    });
  }

  // On claude.ai a link cannot save a file, but the page may ask for it.
  window.claude?.use('downloads').then((downloads) => {
    for (const link of document.querySelectorAll('.save')) {
      link.hidden = !downloads;
      link.addEventListener('click', async (event) => {
        event.preventDefault();
        try {
          const file = await fetch(link.getAttribute('href'));
          await downloads.save({ filename: link.download, data: await file.blob() });
        } catch {
          say(link, 'Not saved');
        }
      });
    }
  });
}
</script>
</body>
</html>
`;
}
