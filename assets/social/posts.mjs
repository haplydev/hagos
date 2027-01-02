// The posts, in the order to post them: the scene with that name (scenes/),
// and what to write with it.
//   text     the post, 280 characters at most
//   details  more about the feature: one long post, or a thread with a post for
//            each paragraph (280 characters at most in each)
//   reply    the last reply, with the link
//   alt      what the picture shows, for those who cannot see it
//   stills   the pictures of the phone app the scene uses (phones.mjs)
// The apps, tasks and numbers in the scenes are made up, except in itself,
// which counts the pull requests in Git. Do not write as if they are real.

const words = (name, count) => Array.from({ length: count + 1 }, (_, n) => `${name}-${n}`);

export const posts = [
  {
    name: 'worktree',
    title: 'What each task gets',
    text: `What does each agent get in Hagos? Its own everything.

Own folder, own branch, own ports, own URL, own database.

So five of them can run your app at the same time.`,
    details: `It is a normal Git worktree, inside your repo in .worktrees. The agent changes files there, and your own checkout stays as it is.

Ports: Hagos finds a free number, copies your .env and writes new ports in it. Your app runs on 3000, the first task on 3010, the next on 3020. No more “port 3000 is already in use”.

URL: each task gets a name, like eng-123.myapp.local. Open two of them side by side in the browser, and see which one you like.

Database: one line in the config makes a copy before the agent starts, and one line removes it.

When the PR is merged, hagos gc removes all of it: the folder, the branch and the database. Or turn on auto_gc, and it happens by itself.`,
    reply: `It works with the setup you have. Hagos reads your repo and writes a first config for you: hagos config init

https://hagos.dev/#database`,
    alt: 'One task. Its own everything. Two tasks next to each other, eng-123 with Claude Code and gh-30 with Codex. Each has its own branch, folder, ports (3010 and 3020), URL and database.',
  },
  {
    name: 'diff',
    title: 'Notes on the diff',
    stills: ['diff'],
    text: `Reviewing an agent’s code in a chat is slow. “In Summary, the line with total, no, the other one…”

In Hagos you tap the line and write what is wrong. The agent gets the file, the line and the code.`,
    details: `The diff shows all the branch changed since it left main: commits, changes that are not committed yet, and new files. It is there before there is a PR.

Did another agent review the code? Then its findings are on the lines they are about.

All your notes go in one message. So the agent reads them together, and does not start on the first while you write the third.

Is the agent busy? Then Hagos does not disturb it. Your notes stay on the phone until you send them again.

In the terminal it is the same: press c on a line in the diff tab, and run hagos comments.`,
    reply: `This is the phone app. It talks to your own Mac over Tailscale, and is never on the public internet.

https://hagos.dev/#phone`,
    alt: 'The diff page of the Hagos phone app. Three red lines in Summary.tsx are now one green line. A note on it says: hide the discount line when there is no code. Under it: 1 comment, and a Send button.',
  },
  {
    name: 'proof',
    title: 'A PR with proof',
    stills: ['pr-tall'],
    text: `Agents are good at saying “done”.

So with Hagos, the agent’s PR must say three things:

– what it changes
– proof that it works
– what can break

I read that before I read any code.`,
    details: `Before the PR opens, the agent must read its own change again, like a strict reviewer who did not write it. It gets a list: What if it runs twice? What if a step fails halfway? Which other code uses this?

Then it writes the PR text. First a summary, with the smallest picture that makes the change clear.

Evidence: a test that failed before and passes now, or real output. It may not make anything up. If there is no proof, it must say so.

Merge Danger: is it easy to roll back, and what else can it break? A new colour on a button and a change in the database should not look the same.

You can change both prompts, so it asks for what your team wants to see.`,
    reply: `The style is from Matt Pocock’s PR skill: https://github.com/mattpocock/skills

And Hagos: https://hagos.dev`,
    alt: 'A pull request in three parts. Summary: a discount code was taken off twice, now it comes off once. Evidence: a picture of the checkout with the right total. Merge Danger: a two-way door, and a small blast radius, as only checkout uses this total.',
  },
  {
    name: 'loop',
    title: 'A loop, line by line',
    text: `An agent that works each night is five lines of config.

When, what, only if, how many, and how far.

This one fixes the oldest bug and leaves a draft PR for the morning.`,
    details: `at: the time of day. Add days = ["sat"] for a job once a week. Or use every = "2h" in place of both.

prompt: the same as you would type yourself. Each run is a new agent in a new worktree. It is told what the last 5 runs found, so it does not do the same work again.

check: your own command, run first. If it fails, no agent starts, and it costs nothing.

max_waiting: how many open PRs this loop may have. With 1, it stops until you merge or close the one you have. This is the most important line. It is easy to make more PRs than you can read.

ship: "draft" for a draft PR, true for a ready one, false for only a report.`,
    reply: `Try it before you turn it on. With on = false in the config, this starts one run now, and no more: hagos loop run triage

https://hagos.dev/#loops`,
    alt: 'The config of a loop, line by line. at 02:00: each night. prompt, fix the oldest bug: each run is a new agent in a new worktree. check: no bugs, then no agent starts. max_waiting 1: never a second PR while one is open. ship draft: it opens a draft.',
  },
  {
    name: 'five',
    video: true,
    title: 'What Hagos is for',
    text: `One coding agent is easy. Five at once is hard.

They want the same port, change the same files, and wait for an answer while you look at another window.

Hagos gives each one its own place, and tells you who needs you.`,
    reply: `It runs on your Mac, with the agents you already have: Claude Code, Codex, Pi, Antigravity or Grok Build.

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
    reply: `Claude Code, Codex, Pi, Antigravity and Grok Build. Mix them as you like: one writes, another reviews.

https://hagos.dev/#what`,
    alt: 'Not a new agent: it starts the ones you have. Not a cloud: it runs on your Mac, with your own accounts. Not hidden: every agent runs in a normal terminal.',
  },
];

export const fileOf = (post) => `hagos-${post.name}.${post.video ? 'mp4' : 'png'}`;

// textOf is one of a post's texts. Some need what render.mjs counts in Git.
export const textOf = (post, facts, part = 'text') =>
  typeof post[part] === 'function' ? post[part](facts) : post[part];
