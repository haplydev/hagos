// The posts, in the order to post them: the scene with that name (scenes/),
// and what to write with it.
//   text   the post, 280 characters at most
//   reply  the first reply, with the link
//   alt    what the picture shows, for those who cannot see it
//   stills the pictures of the phone app the scene uses (phones.mjs)
// The apps, tasks and numbers in the scenes are made up, except in itself,
// which counts the pull requests in Git. Do not write as if they are real.

const words = (name, count) => Array.from({ length: count + 1 }, (_, n) => `${name}-${n}`);

export const posts = [
  {
    name: 'five',
    video: true,
    title: 'What Hagos is for',
    text: `One coding agent is easy. Five at once is hard.

They want the same port, change the same files, and wait for an answer while you look at another window.

Hagos gives each one its own place, and tells you who needs you.`,
    reply: `It runs on your Mac, with the agents you already have: Claude Code, Codex, Pi or Antigravity.

https://hagos.dev`,
    alt: 'Terminal windows with errors pile up: a port in use, a merge conflict, an agent that waits. Then they become a tidy list of five tasks, each with its own URL, and an alert says that fix-auth needs your input.',
  },
  {
    name: 'prompt',
    title: 'Build your own',
    text: `Don’t install Hagos.

Give this prompt to your agent, and build your own small one. It will fit the way you work better than mine does.

You can copy the prompt from the link in the reply.`,
    reply: `The prompt: https://hagos.dev/#build

And if you build one, show me. I want to steal your ideas.`,
    alt: ({ prompt }) => `Don’t install Hagos. Give your agent this prompt, and build your own. The prompt: ${prompt}`,
  },
  {
    name: 'photo',
    video: true,
    title: 'Phone app',
    stills: [
      ...words('new', 12),
      ...words('reply', 4),
      ...['home', 'chat', 'pr', 'pr-ask', 'pr-merged'],
    ],
    text: `Found a bug on your phone? Fix it there too.

Send a photo. An agent finds the cause, and asks one question. You answer in four words, look at the fix and tap merge.`,
    reply: `The phone app talks to your own Mac over Tailscale. It is never on the public internet.

https://hagos.dev/#phone`,
    alt: 'The Hagos phone app, step by step: a photo of a checkout with a wrong total, the agent that asks if a code also makes shipping cheaper, the answer “No, only the items”, and the pull request that is merged.',
  },
  {
    name: 'vote',
    title: 'Vote: three designs',
    text: `You ask for a new pricing page, and get three to choose from.

Which one do you ship: 1, 2 or 3?`,
    reply: `These three are an example. Get your own with one line:

hagos variants 3 "redesign the pricing page"

https://hagos.dev`,
    alt: 'Three designs of a pricing page. 1 is a table with all plans. 2 has three cards with one price each. 3 asks how many you are, and shows what you pay.',
  },
  {
    name: 'review',
    video: true,
    title: 'Second-agent review',
    text: `Claude wrote it.
Codex found two bugs.
Claude fixed both.

You typed one line:
hagos review eng-123 --fix`,
    reply: `Turn on auto_review, and you don’t type that line either. New commits get a review by themselves, 2 rounds at most.

https://hagos.dev`,
    alt: 'Code by Claude Code. Codex marks two lines, one because a discount is applied twice and one because of rounding. Claude writes both lines again, and both comments say fixed.',
  },
  {
    name: 'merge',
    title: 'Auto-merge',
    text: `An agent’s PR that merges by itself? Sounds scary.

So Hagos waits for green checks, for the review, and until all PR comments are handled. And it always says what it waits for.

It is off until you turn it on.`,
    reply: `It is one line for each repo: auto_merge = true

https://hagos.dev/#autonomy`,
    alt: 'A log. 14:02 not merged yet: checks are still running. 14:09 not merged yet: 1 check failed. 14:21 not merged yet: a review is running or due. 14:26 not merged yet: the agent has not had all PR comments. 14:40 merged.',
  },
  {
    name: 'variants',
    video: true,
    title: 'Variants',
    text: `Can’t decide on a design? Then don’t.

hagos variants 3 "redesign the pricing page"

Three agents go three different ways. You try all of them live and keep one. It opens the PR.`,
    reply: `Write a note when you pick: “add annual toggle”, or “take the header from 1”. The code of the other two is saved in Git for 30 days.

https://hagos.dev`,
    alt: 'One command makes three designs of a pricing page: a table, three cards, and one that asks for the team size. The second is picked, gets a toggle for yearly prices, and a pull request is opened.',
  },
  {
    name: 'itself',
    title: 'Hagos is made with Hagos',
    text: ({ merged, days }) => `${merged} pull requests merged in ${days} days.

Hagos is made with Hagos. When something in it is annoying, we are the first to know.`,
    reply: `Start work, review it, answer it, merge it: we use it for all of that, every day.

https://hagos.dev`,
    alt: ({ merged, days }) => `${merged} amber squares, one for each merged pull request. ${merged} pull requests merged in ${days} days. Hagos is made with Hagos.`,
  },
  {
    name: 'night',
    video: true,
    title: 'Loops',
    text: `23:42 You go to sleep.
02:00 An agent takes the oldest bug.
02:44 Checks are green. Merged.
07:00 You read about it with your coffee.

A loop is a prompt on a timer. You decide if it may merge.`,
    reply: `Give it a check command, and no agent starts when there is nothing to do. Then the night costs nothing.

https://hagos.dev/#loops`,
    alt: 'A clock runs through the night. At 02:00 an agent finds a data race in a webhook and opens a pull request. At 02:44 it is merged. At 07:00 the sun is up, and an alert says 12 changes in 3 repos.',
  },
  {
    name: 'alone',
    title: 'With and without',
    text: `Same agents. Same Mac.

Which side are you on today, and what annoys you the most?`,
    reply: `The classic: which one of all these windows waits for me now?

https://hagos.dev/#what`,
    alt: 'Two columns. Agents alone: they write over each other’s files, all want port 3000, you look in every window, you read all the code first, you copy red checks back. Agents with Hagos: own copy of the repo, own ports and URL, your phone tells you who waits, another agent reviews first, and red checks go to the agent that wrote the code.',
  },
  {
    name: 'pick',
    video: true,
    title: 'Point at it',
    text: `“The blue button. No, the other one. A bit more round.”

Stop describing it. Click on it in your app and write a note. The agent gets the HTML, the CSS and a screenshot.`,
    reply: `It works in the app of each task, on its own local URL. You add nothing to your code.

https://hagos.dev`,
    alt: 'A checkout page in a browser. The mouse picks the blue pay button, and a note says: green and round, like the button on the start page. The agent gets the code behind it, and the button becomes green and round.',
  },
  {
    name: 'autonomy',
    video: true,
    title: 'Autonomy',
    text: `How far do you let an agent go alone?

1. local: never pushes
2. draft: draft PRs only
3. pr: real PRs, you merge
4. automerge: merges when all is green

Each repo can have its own. Which one is yours?`,
    reply: `It is a limit for all that runs without you: loops, plugins and the agents. Not a sandbox, but a rule they follow. The repo can turn it down, never up.

https://hagos.dev/#autonomy`,
    alt: 'A lever with four places: local, draft, pr and automerge. It goes to the top, and then back down to pr. You set it for each repo. The repo can turn it down. Only you turn it up.',
  },
  {
    name: 'database',
    title: 'A database for each task',
    text: `Two agents, one database. The first one runs a migration.

Guess what happens to the second one.

Give each task its own copy: made before the agent starts, and removed with the task.`,
    reply: `It is your own commands, so it works with any database. An example for Postgres:

https://hagos.dev/#database`,
    alt: 'Three agents, three databases: myapp_wt1 for eng-123, myapp_wt2 for fix-auth and myapp_wt3 for gh-30. Under them the config that makes and removes them, with createdb and dropdb.',
  },
  {
    name: 'goal',
    video: true,
    title: 'Workstreams',
    text: `“Customers can pay with a gift card.”

One sentence. Three repos.

A lead agent makes a plan, and you say go. Each repo gets its own agent and its own PR, merged in the right order.`,
    reply: `No code is written before you say go. After that you talk to one agent, the lead, and not to all of them.

https://hagos.dev/#workflows`,
    alt: 'A goal, and under it a line with four stops: the lead, billing, myapp and mobile. The lead makes a plan and you tap Go. Billing is merged first, then myapp and mobile start, and they are merged too.',
  },
  {
    name: 'deploy',
    title: 'Smoke checks',
    text: `The deploy broke /cart.

Hagos opens your pages in Chrome after each deploy. When one is broken, you get an alert. And an agent works on it already.`,
    reply: `It is the Smoke plugin, one of 14 that come with Hagos. Your deploy tool tells Hagos when a deploy is done, and Smoke does the rest.

https://hagos.dev/#plugins`,
    alt: 'An alert on a locked phone. acme/myapp: the deploy broke /cart. /cart: answered 500. An agent works on it.',
  },
  {
    name: 'eink',
    title: 'E Ink theme',
    stills: ['home', 'home-dark', 'home-eink'],
    text: `Yes, the Hagos phone app has an E Ink theme.

For you who check on your agents from an e-reader in the sun.`,
    reply: `It is a web page on your own network, so it opens in the browser you have there.

https://hagos.dev/#phone`,
    alt: 'Three phones with the list of agents in Hagos: one light, one dark, and in front one in black and white for E Ink screens.',
  },
  {
    name: 'machines',
    title: 'Machines',
    text: `Is your Mac full? Send the work to another machine.

The Linux box at home, your own VM, or a cloud machine that starts when work waits and goes away when it is idle.

hagos --on vm-1 ENG-123`,
    reply: `All of them are in one list, on your Mac and on your phone.

https://hagos.dev/#anywhere`,
    alt: 'Any agent. Any machine. Lines go from This Mac to home-box, vm-1, hetzner-1 and fly-1, each with what it does now.',
  },
  {
    name: 'undo',
    title: 'Undo',
    text: `hagos destroy eng-123 --force

…that was the wrong one.

No problem. Hagos first saves the code in Git, also changes you never committed. You have 30 days to get it back.`,
    reply: `Without --force it stops, and says what would be lost. Files that Git ignores, like .env, are not saved.

https://hagos.dev`,
    alt: 'Removed the wrong worktree? Get it back. A terminal where hagos destroy --force says that the work is saved for 30 days, and prints the command to get it back.',
  },
  {
    name: 'nots',
    title: 'What it is not',
    text: `What Hagos is not:

– a new agent
– a cloud service
– one more account

It runs the agents you have, on your Mac, in normal terminals. That’s it.`,
    reply: `Claude Code, Codex, Pi and Antigravity. Mix them as you like: one writes, another reviews.

https://hagos.dev/#what`,
    alt: 'Not a new agent: it starts the ones you have. Not a cloud: it runs on your Mac, with your own accounts. Not hidden: every agent runs in a normal terminal.',
  },
];

export const fileOf = (post) => `hagos-${post.name}.${post.video ? 'mp4' : 'png'}`;

// textOf is one of a post's texts. Some need what render.mjs counts in Git.
export const textOf = (post, facts, part = 'text') =>
  typeof post[part] === 'function' ? post[part](facts) : post[part];
