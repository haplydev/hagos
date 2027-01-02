// A made-up hub for the site's phone screenshots: the answers the phone app
// gets, in the shapes of phone/src/model.ts. The names match the other demos
// in site/index.html (eng-123 and its PR #412, fix-auth, gh-30, sentry-4x), and
// the plan limits are the ones in its Mac panel.

// The time on the phone in every picture, also in the site's status bars.
export const now = new Date('2026-11-13T09:41:00+01:00');

const ago = (minutes) => new Date(now - minutes * 60_000).toISOString();
const at = (time) => new Date(`2026-11-${time}:00+01:00`).toISOString();

const pane = {
  checkout: 'w5:p1',
  auth: 'w2:p1',
  safari: 'w3:p1',
  drawer: 'w4:p1',
  cart: 'w6:p1',
  lead: 'w7:p1',
  giftCheckout: 'w8:p1',
  giftApp: 'w9:p1',
};

export const pages = {
  chat: `#a/${encodeURIComponent(pane.checkout)}`,
  pr: `#a/${encodeURIComponent(pane.checkout)}/pr`,
  diff: `#a/${encodeURIComponent(pane.checkout)}/diff`,
  terminal: `#a/${encodeURIComponent(pane.auth)}`,
  sentry: `#a/${encodeURIComponent(pane.cart)}/pr`,
  workstream: '#w/gift-cards',
};

const checkout = {
  pane: pane.checkout,
  name: 'eng-123',
  repo: 'myapp',
  kind: 'claude',
  status: 'working',
  description: 'Fix checkout totals with discounts',
  branch: 'haplydev/eng-123',
  started: ago(0),
  canOpen: true,
};

const agents = [
  checkout,
  {
    pane: pane.auth,
    name: 'fix-auth',
    repo: 'myapp',
    kind: 'claude',
    status: 'blocked',
    description: 'Refresh tokens before they expire',
    branch: 'haplydev/fix-auth',
    prNumber: 408,
    prStatus: 'waiting',
    pr: 'https://github.com/acme/myapp/pull/408',
    started: ago(9),
    canOpen: true,
  },
  {
    pane: pane.safari,
    name: 'gh-30',
    repo: 'myapp',
    kind: 'codex',
    status: 'working',
    description: 'Login fails on Safari',
    branch: 'haplydev/gh-30',
    machine: 'vm-1',
    started: ago(11),
  },
  {
    pane: pane.drawer,
    name: 'sentry-4x',
    repo: 'myapp',
    kind: 'agy',
    status: 'done',
    description: 'Fix the cart drawer',
    branch: 'haplydev/sentry-4x',
    review: 'clean',
    prNumber: 411,
    prStatus: 'approved',
    pr: 'https://github.com/acme/myapp/pull/411',
    started: ago(48),
  },
];

const loops = [
  {
    key: 'myapp/triage',
    name: 'triage',
    repo: 'myapp',
    owner: 'myapp',
    schedule: 'every 2h',
    next: 'in 42m',
    on: true,
    paused: false,
    can_run: true,
    busy: 0,
    prs: 1,
    unread: 1,
    today: '$1.20',
    week: '$7.85',
    last_kind: 'pr',
    last: {
      text: 'Fixed a race in the webhook retry, with a failing test first. Opened #415.',
      started: ago(78),
      pr: 'https://github.com/acme/myapp/pull/415',
    },
  },
  {
    key: 'myapp/security',
    name: 'security',
    repo: 'myapp',
    owner: 'myapp',
    schedule: 'at 02:00 on sat',
    next: 'in 16h',
    on: true,
    paused: false,
    can_run: true,
    busy: 0,
    prs: 0,
    unread: 0,
    today: '-',
    week: '$2.10',
    last_kind: 'nothing',
    last: { text: 'No new auth paths since last week.', started: ago(8_000) },
  },
];

// The workstream in the site's "One goal, many repos" workflow. Its lead has a
// plan that waits for your go, or its last PRs are ready to merge.
const lead = {
  pane: pane.lead,
  name: 'gift-cards',
  repo: 'workstreams',
  kind: 'claude',
  status: 'idle',
  description: 'Pay with a gift card',
  branch: 'haplydev/gift-cards',
  started: ago(6),
  workstream: 'gift-cards',
  lead: true,
};

const giftPieces = [
  {
    name: 'gift-card-api',
    repo: 'billing',
    task: 'Keep the balance of a gift card, and take money from it',
    status: 'merged',
    pr: 'https://github.com/acme/billing/pull/91',
    prState: 'merged',
  },
  {
    name: 'gift-card-checkout',
    repo: 'myapp',
    pane: pane.giftCheckout,
    task: 'Add a field for the gift card in checkout',
    status: 'done',
    pr: 'https://github.com/acme/myapp/pull/419',
    prState: 'open',
  },
  {
    name: 'gift-card-app',
    repo: 'mobile',
    pane: pane.giftApp,
    task: 'Add the same field in the app',
    status: 'done',
    pr: 'https://github.com/acme/mobile/pull/214',
    prState: 'open',
  },
];

const giftAgents = giftPieces
  .filter((p) => p.pane)
  .map((p) => ({
    pane: p.pane,
    name: p.name,
    repo: p.repo,
    kind: 'claude',
    status: p.status,
    description: p.task,
    branch: `haplydev/${p.name}`,
    prNumber: Number(p.pr.split('/').pop()),
    prStatus: 'approved',
    pr: p.pr,
    started: ago(40),
    workstream: 'gift-cards',
  }));

function workstream(scene) {
  const planning = scene === 'planning';
  return {
    name: 'gift-cards',
    goal: 'Customers can pay with a gift card in myapp',
    status: planning ? 'planning' : 'active',
    waits: planning
      ? 'you: your go to the plan'
      : 'the PR of gift-card-checkout (myapp), gift-card-app (mobile)',
    go: planning,
    done: planning ? 0 : 1,
    pieces: planning ? [] : giftPieces,
    repos: ['myapp', 'billing', 'mobile'],
  };
}

const workstreamPlan = (scene) => ({
  status: scene === 'planning' ? 'planning' : 'active',
  at: ago(2),
  plan: `1. **billing** keeps the balance of each gift card, and takes money from it.
2. **myapp** gets a field for the gift card in checkout.
3. **mobile** gets the same field in the app.

**Order:** billing first. The other two start when it is merged, as they need its API.

**Decided:** a card with money left can be used again.

**Not sure:** can a customer use two cards on one order? I plan for one.

repos: billing, myapp, mobile`,
});

// The repos Hagos suggests for the goal, as in workstreamrepos.go.
const suggested = [
  { path: '~/dev/myapp', name: 'myapp', ticked: true, why: 'named in the goal' },
  {
    path: '~/dev/billing',
    name: 'billing',
    ticked: true,
    why: 'with myapp in "Refunds from the order page" (Nov 3)',
  },
  {
    path: '~/dev/mobile',
    name: 'mobile',
    ticked: true,
    why: 'with myapp in "Refunds from the order page" (Nov 3)',
  },
  {
    path: '~/dev/admin',
    name: 'admin',
    why: 'not used in "Refunds from the order page" (Nov 3)',
  },
];

// scene is how far eng-123 is:
//   before    not started yet
//   started   just started (any other name)
//   shipped   its PR is ready to merge
// or how far the workstream gift-cards is (it is only in these):
//   planning  its plan waits for your go
//   pieces    one PR is merged, and two are ready
export function state(scene) {
  let list = agents;
  const streams = ['planning', 'pieces'].includes(scene) ? [workstream(scene)] : [];
  if (scene === 'before') {
    list = agents.slice(1);
  } else if (scene === 'shipped') {
    const done = {
      ...checkout,
      status: 'done',
      review: 'clean',
      prNumber: 412,
      prStatus: 'approved',
      pr: 'https://github.com/acme/myapp/pull/412',
      started: ago(34),
    };
    list = [done, ...agents.slice(1)];
  } else if (scene === 'planning') {
    list = [lead, ...agents];
  } else if (scene === 'pieces') {
    list = [lead, ...giftAgents, ...agents];
  }

  return {
    agents: list,
    loops,
    loopTemplates: ['deps', 'docs', 'security', 'triage'],
    loopRunAgent: true,
    jobs: [],
    manageQueue: true,
    queue: [
      {
        id: 4,
        version: 'dark-mode',
        editable: true,
        added: ago(6),
        repo: 'myapp',
        task: 'Add dark mode to settings',
        status: 'waiting',
      },
    ],
    drafts: [],
    pages: [{ plugin: 'digest', title: 'Digest', href: '/p/digest/' }],
    repos: ['myapp', 'billing', 'mobile'],
    repoDirs: ['~/dev'],
    defaultRepo: 'myapp',
    kinds: ['claude-code', 'codex', 'pi-coding-agent', 'antigravity', 'grok-build'],
    harness: 'claude-code',
    choices: {
      'claude-code': {
        models: ['opus', 'sonnet', 'haiku'],
        efforts: ['low', 'medium', 'high'],
      },
    },
    machines: ['local', 'vm-1', 'hetzner'],
    gh: true,
    workstreams: streams,
    newWorkstream: true,
    changeRepos: true,
  };
}

const messages = [
  {
    from: 'you',
    text: 'ENG-123 Customers pay too little with a discount code. See the photo.',
    at: ago(12),
    shots: ['checkout.png'],
  },
  {
    from: 'agent',
    text: 'Found it. `totals.ts` takes the discount off twice: on each line, and again on the sum.\n\nShould a code also make **shipping** cheaper? It does today.',
    at: ago(8),
  },
  { from: 'you', text: 'No, only the items', at: ago(2) },
  {
    from: 'agent',
    text: 'OK. I take it off once, only on the items, and add a test for both.',
    at: ago(1),
    progress: true,
  },
];

const colors = { green: '#39d167', purple: '#b8a6ff', red: '#ff5a4a' };
const line = (...runs) => ({
  runs: runs.map((r) => (typeof r === 'string' ? { t: r } : r)),
});
const dim = (t) => ({ t, dim: true });
const color = (name, t) => ({ t, fg: colors[name] });

const screen = [
  line(
    color('green', '⏺'),
    " I'll refresh the token a minute before it expires, and retry once on a 401.",
  ),
  line(''),
  line(color('green', '⏺'), ' ', { t: 'Update', b: true }, '(src/auth/session.ts)'),
  line(dim('  ⎿  Added 1 line, removed 1 line')),
  line(dim('  42'), '   const exp = token.expiresAt'),
  line(dim('  43'), color('red', ' - if (now > exp) {')),
  line(dim('  43'), color('green', ' + if (now > exp - 60_000) {')),
  line(dim('  44'), '     await refresh()'),
  line(''),
  line(color('purple', '─'.repeat(36))),
  line(' ', { t: 'Bash command', b: true }),
  line(''),
  line('   pnpm test src/auth'),
  line(dim('   Run the auth tests')),
  line(''),
  line(' Do you want to proceed?'),
  line(color('purple', ' ❯ 1. Yes')),
  line("   2. Yes, and don't ask again"),
  line('   3. No'),
];

const usage = {
  plans: [
    {
      tool: 'claude-code',
      title: 'Claude Code',
      limited: false,
      seen: ago(1),
      windows: [
        { name: '5h', title: '5 hours', used: 36, resetsAt: at('13T12:00') },
        { name: '7d', title: 'week', used: 54, resetsAt: at('16T09:00') },
      ],
    },
    {
      tool: 'codex',
      title: 'Codex (plus)',
      limited: false,
      seen: ago(4),
      windows: [
        { name: '5h', title: '5 hours', used: 22, resetsAt: at('13T13:20') },
        { name: '7d', title: 'week', used: 41, resetsAt: at('17T08:30') },
      ],
    },
  ],
};

const merged = [
  [410, 'myapp', 'Keep the cart when you log in', 96, 14, 55],
  [89, 'billing', 'Retry webhooks only once per order', 61, 9, 190],
  [407, 'myapp', 'Upgrade the date picker', 22, 31, 460],
  [212, 'mobile', 'Show the order number on the receipt', 48, 3, 1_020],
].map(([number, repo, title, additions, deletions, minutes]) => ({
  number,
  repo,
  title,
  additions,
  deletions,
  url: `https://github.com/acme/${repo}/pull/${number}`,
  mergedAt: ago(minutes),
  checkout: repo,
}));

// pr is PR #412. fixed is a picture of the app after the fix, as a data URL.
const pr = (fixed) => ({
  number: 412,
  title: 'Take the discount off once in checkout',
  status: 'approved',
  url: 'https://github.com/acme/myapp/pull/412',
  additions: 38,
  deletions: 12,
  changedFiles: 3,
  html: `<h2>Summary</h2>
<p>A discount code was taken off twice, so customers paid too little. Now it comes off once, and only on the items.</p>
<h2>Evidence</h2>
<p><img src="${fixed}" alt="Checkout with the right total"></p>
<h2>Merge Danger</h2>
<p><strong>Door:</strong> two-way</p>
<p><strong>Blast Radius:</strong> small. Only checkout uses this total.</p>`,
});

// changed is a file of a diff, from its hunks as git prints them.
function changed(path, hunks, before = `a/${path}`) {
  const count = (sign) => hunks.split('\n').filter((l) => l.startsWith(sign)).length;
  return {
    path,
    added: count('+'),
    deleted: count('-'),
    patch: `diff --git a/${path} b/${path}\n--- ${before}\n+++ b/${path}\n${hunks}`,
  };
}

// diff is what PR #412 changed: as many files and lines as pr says.
const diff = {
  name: 'eng-123',
  base: 'main',
  files: [
    changed(
      'src/checkout/Summary.tsx',
      `@@ -8,9 +8,7 @@ import { money } from '../money';
 
 export function Summary({ cart, discount }: Props) {
-  const total = computeTotal(cart, discount);
-  const full = computeTotal(cart);
-  const off = full - total;
+  const { off, total } = computeTotal(cart, discount);
 
   return (
     <dl className="summary">
       <dt>Discount</dt>
`,
    ),
    changed(
      'src/checkout/totals.ts',
      `@@ -3,16 +3,14 @@ import { sum } from '../math';
 
-const lineTotal = (line: Line, discount?: Discount) => {
-  const full = line.price * line.quantity;
-  return discount ? full * (1 - discount.percent / 100) : full;
-};
+const lineTotal = (line: Line) => line.price * line.quantity;
 
-export function computeTotal(cart: Cart, discount?: Discount) {
-  const items = sum(cart.lines.map((l) => lineTotal(l, discount)));
-  const total = items + cart.shipping;
-
-  return discount ? total * (1 - discount.percent / 100) : total;
+// The discount comes off once, and only on the items.
+export function computeTotal(cart: Cart, discount?: Discount) {
+  const items = sum(cart.lines.map(lineTotal));
+  const off = discount ? items * (discount.percent / 100) : 0;
+
+  return { off, total: items - off + cart.shipping };
 }
 
 export function itemCount(cart: Cart) {
   return sum(cart.lines.map((line) => line.quantity));
 }
`,
    ),
    changed(
      'src/checkout/totals.test.ts',
      `@@ -0,0 +1,30 @@
+import { expect, test } from 'vitest';
+
+import { computeTotal, itemCount } from './totals';
+
+const cart = {
+  shipping: 5,
+  lines: [
+    { price: 40, quantity: 2 },
+    { price: 40, quantity: 1 },
+  ],
+};
+
+test('no discount', () => {
+  expect(computeTotal(cart)).toEqual({ off: 0, total: 125 });
+});
+
+test('the discount comes off once', () => {
+  const { off, total } = computeTotal(cart, { percent: 10 });
+
+  expect(off).toBe(12);
+  expect(total).toBe(113);
+});
+
+test('a discount does not make shipping cheaper', () => {
+  expect(computeTotal(cart, { percent: 100 }).total).toBe(5);
+});
+
+test('counts each item', () => {
+  expect(itemCount(cart)).toBe(3);
+});
`,
      '/dev/null',
    ),
  ],
};

const sentryPR = {
  number: 417,
  title: 'Open the cart drawer when the cart is empty',
  status: 'approved',
  url: 'https://github.com/acme/myapp/pull/417',
  additions: 24,
  deletions: 3,
  changedFiles: 2,
  html: `<h2>Summary</h2>
<p>The cart drawer stopped with <code>cart.items is undefined</code> when the cart was empty. Now it opens and says that the cart is empty.</p>
<p>Fixes MYAPP-JS-19E</p>
<h2>Evidence</h2>
<ul><li>A new test opens the drawer with an empty cart. It failed before the fix.</li><li>All 18 cart tests pass.</li></ul>
<h2>Merge Danger</h2>
<p>Low. Only the drawer changes.</p>`,
};

// The reasons are the ones from merge.go, as mergebutton.go writes them.
const merge = (number, blocks = []) => ({
  number,
  state: 'open',
  head: 'a'.repeat(40),
  base: 'main',
  method: 'squash',
  blocks,
});

const triage = {
  file: '~/.config/hagos/config.toml',
  on: true,
  repo_harness: 'claude-code',
  mine: {
    every: '2h',
    check: "gh issue list --label bug --limit 1 --json number --jq length | grep -qv '^0$'",
    backoff: true,
    prompt: 'Reproduce the oldest bug issue with a failing test, then fix it.',
  },
};

// answer is the JSON for GET path, or undefined when the hub has no such
// path. pictures has the app with the bug, and with the fix.
export function answer(path, scene, pictures) {
  if (/^\/api\/agents\/[^/]+\/app$/.test(path)) {
    return { state: 'off' };
  }
  const answers = {
    '/api/state': () => state(scene),
    '/api/usage': () => usage,
    '/api/merged': () => ({ prs: merged }),
    '/api/issues/counts': () => ({ repos: [] }),
    '/api/loops/myapp/triage/settings': () => triage,
    '/api/workstreams/repos': () => ({ repos: suggested }),
    '/api/workstreams/gift-cards': () => workstreamPlan(scene),
    [`/api/agents/${pane.checkout}/messages`]: () => ({
      status: 'working',
      messages,
    }),
    [`/api/agents/${pane.checkout}/pr`]: () =>
      pr(`data:image/png;base64,${pictures.fixed.toString('base64')}`),
    [`/api/agents/${pane.checkout}/diff`]: () => diff,
    [`/api/agents/${pane.checkout}/merge`]: () => merge(412),
    [`/api/agents/${pane.cart}/pr`]: () => sentryPR,
    [`/api/agents/${pane.cart}/merge`]: () =>
      merge(417, [{ reason: 'Checks are still running.' }]),
    [`/api/agents/${pane.auth}/screen`]: () => ({
      status: 'blocked',
      lines: screen,
    }),
  };
  return answers[path]?.();
}

// checkoutPage is the app the agents work on: a checkout with a discount
// code. With the bug the code comes off twice.
export function checkoutPage(fixed) {
  const [discount, total] = fixed ? ['−$12.00', '$113.00'] : ['−$24.00', '$101.00'];
  return `<!doctype html><meta charset="utf-8"><meta name="viewport" content="width=device-width"><style>
body { margin: 0; padding: 26px 28px; background: #fff; color: #1c1f26; font: 17px/1.3 -apple-system, sans-serif; }
h1 { margin: 0 0 14px; font-size: 25px; letter-spacing: -.02em; }
p { display: flex; justify-content: space-between; margin: 0; padding: 11px 0; border-top: 1px solid #e7e9ee; }
.code { color: #0a7d4b; }
.total { font-size: 21px; font-weight: 700; }
b { display: block; margin-top: 12px; padding: 14px; border-radius: 12px; background: #3457d5; color: #fff; text-align: center; }
</style><h1>Checkout</h1>
<p><span>2 items</span><span>$120.00</span></p>
<p class="code"><span>Code WINTER10</span><span>${discount}</span></p>
<p><span>Shipping</span><span>$5.00</span></p>
<p class="total"><span>Total</span><span>${total}</span></p>
<b>Pay ${total}</b>`;
}
