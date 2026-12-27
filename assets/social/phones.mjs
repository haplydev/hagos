// The pictures of the real phone app that the scenes show, in more steps than
// the site has: words that are typed, a question before its answer, a merge.
import { answer, pages } from '../phone-shots/hub.mjs';
import { screens } from '../phone-shots/screens.mjs';

const bug = 'ENG-123 Customers pay too little with a discount code. See the photo.';
const reply = 'No, only the items';

// typed is a still for each word more: name-0 has none.
const typed = (name, text, still) => {
  const words = text.split(' ');
  return Object.fromEntries(
    [...Array(words.length + 1).keys()].map((n) => [
      `${name}-${n}`,
      still(words.slice(0, n).join(' ')),
    ]),
  );
};

const addPhoto = `
  const photo = await (await fetch('checkout.png')).blob();
  const clip = new DataTransfer();
  clip.items.add(new File([photo], 'checkout.png', { type: 'image/png' }));
  find('#task').dispatchEvent(new ClipboardEvent('paste', { clipboardData: clip, bubbles: true, cancelable: true }));`;

// The button in an open question.
const question = '[data-dmk-modal][data-open]:not(.sheet) section button';

export const stills = {
  home: screens.home,
  'home-dark': { ...screens.home, theme: 'dark' },
  'home-eink': { ...screens.home, theme: 'eink' },
  chat: screens.chat,
  pr: screens.pr,
  // All of the PR's text in one picture.
  'pr-tall': { ...screens.pr, height: 1150 },
  diff: screens.diff,

  ...typed('new', bug, (text) => ({
    scene: 'before',
    ready: '#taskPhotos img',
    act: `
      await click('.composeShortcut');
      type('#task', '${text}');
      type('#repo', 'myapp');
      ${addPhoto}`,
  })),
  ...typed('reply', reply, (text) => ({
    page: pages.chat,
    mode: 'chat',
    scene: 'ask',
    ready: '.bubble .shots img',
    act: `await until('#msg'); type('#msg', '${text}');`,
  })),

  'pr-ask': { ...screens.pr, act: `await click('#merge');`, ready: question },
  'pr-merged': {
    ...screens.pr,
    scene: 'merging',
    act: `
      await click('#merge');
      await click('${question}');
      while (find('.mergeBox')) await new Promise((r) => setTimeout(r, 25));`,
    ready: '#prView',
  },
};

// hubAnswer is what the made-up hub says in the scenes that only these stills
// have. The other paths get the hub's own answers (hub.mjs).
//   ask      eng-123 waits for an answer
//   merging  its PR can be merged, and is merged after that
let merged = false;

// withCheckout is the state with changes to eng-123, the first agent in it.
function withCheckout(state, changes) {
  const [checkout, ...others] = state.agents;
  return { ...state, agents: [{ ...checkout, ...changes }, ...others] };
}

export function hubAnswer(path, method) {
  const [, scene, ...rest] = path.split('/');
  const api = `/${rest.join('/')}`;

  if (scene === 'ask') {
    if (api === '/api/state') {
      return withCheckout(answer(api, 'started'), { status: 'blocked' });
    }
    if (api.endsWith('/messages')) {
      const chat = answer(decodeURIComponent(api), scene);
      return chat && { status: 'idle', messages: chat.messages.slice(0, 2) };
    }
  }
  if (scene === 'merging') {
    if (api === '/api/state') {
      return withCheckout(answer(api, 'shipped'), merged ? { prStatus: 'merged' } : {});
    }
    if (api.endsWith('/merge')) {
      const merge = answer(api, scene);
      if (method === 'POST') {
        merged = true;
        return { merged, message: 'Merged PR #412.' };
      }
      return { ...merge, state: merged ? 'merged' : 'open' };
    }
  }
  return undefined;
}
