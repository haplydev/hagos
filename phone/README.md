# Phone app

The browser, Home Screen app and iOS web view all load the same page. Edit the React components and styles in `src/`. From this directory, with Node and the pnpm version in `package.json`, run

```sh
pnpm install --frozen-lockfile
pnpm format
pnpm lint
pnpm build
cd ..
go test ./internal/phone
```

Oxfmt and Oxlint use the shared `@devmoods/oxc` settings. Run `pnpm format --check` to check formatting without writing files. Linting is type-aware.

Commit `phone/index.html` and `phone/diff.js` with the source changes. The build type-checks the app and bundles the code and CSS into `index.html`. The library that draws a diff ([@pierre/diffs](https://www.npmjs.com/package/@pierre/diffs)) is twice as big as the rest, so it is a file of its own, `diff.js`, which the page loads when you open the first diff. `diff.LICENSES.txt` has the licences of what is in it; the build writes it too. CI and the Release workflow check formatting and lint, rebuild with the frozen lockfile and compare the bytes with the committed files. Local Go builds and the watch service need no JS toolchain.

https://hagos.dev shows pictures of this app. When you change how a screen looks, run `make phone-shots` after the build, look at the new pictures in `site/shots/` and commit them. The App Store shows them too: `make store-shots` ([ios/README.md](../ios/README.md#release-to-the-app-store)).

The Go tests check the source fingerprint and exercise the built page in headless Chrome against fake hubs. Add new top-level build inputs to `build-inputs.txt`. The build and Go tests both hash this list of files followed by the files in `src/`.

Keep static assets such as icons at the top level of `phone/` and include them in the `go:embed` list in `embed.go` in the repo root. Run `go test ./cmd/hagos -run TestPhoneAssetsEmbedded` from the repo root to check the list. The page loads over the tailnet without a CDN. On reload, the browser can revalidate its private copy against the hub's ETag.

- `main.tsx` gives the dashboard and its open pages to `MobileNavigationStack`. `navigation.tsx` knows our links. `pages` there is the history of `@devmoods/ui` (`createStackHistory`), which keeps the open pages in the URL, so a swipe reveals the page that opened the current one. Only the iOS app uses the stack's swipe back: an app on the Home Screen has the one of iOS, and with both the page moves twice. Both slide the pages when you tap. In a browser tab the pages change without a slide. The stack keeps the pages over the keyboard. `platform.ts` owns the iOS bridge, with the tap on the status bar (the page listens, but does not ask for it in `hello` before it is tried on an iPhone), and `useViewport`, which keeps our own sheets and the list over the keyboard.
- Each page is a `MobilePage` of `@devmoods/ui`, with `{...usePage()}` (`ui.tsx`) for its Back button, Escape and E Ink. The terminal, the chat and the diff scroll inside it (`scroll="content"`), and the reply box is its `toolbar`. `--MobilePage-background` and the padding of the bars are in `style.css`.
- On an iPad or a desktop window, `main.tsx` puts the dashboard in a list at the side and gives the stack only the open pages, over `HomePane` (`wide.tsx`). `useRoom` in `platform.ts` says when there is room, also for a PR beside its agent, and sets the class `wide` on the page. The styles are in `wide.css`. `SideEdge` in `wide.tsx` is the edge you drag to resize the list, and `sideWidth` in `platform.ts` has the limits. The width you choose is in `localStorage` (`side`). A link in the list starts a new trail (`reset` in `follow`, `navigation.tsx`); a link in a page adds to it, as on a phone. The shortcuts are in `wide.tsx`, `agents.tsx` (`/`) and `ui.tsx` (Escape). When you change a screen, look at it at 390, 820 and 1440 px.
- `api.ts` handles timeouts, polling and cancellation. Keep requests relative to the hub. Only poll a visible page.
- `laststate.ts` keeps the last answer of `GET state` in `localStorage` (`lastState`), so the page opens with the list you saw last, marked **Updating…**, while the hub works on a new one. Only the same build uses it, for at most 24 hours. A state with `old: true` is from a busy hub that answered with what it knew (`internal/phone/looks.go`): the page asks again after 1 second. Do not say that something is gone from a saved or old state: `useGone` waits for a complete one, and then keeps it gone until it shows up again.
- `composer.tsx` handles new work, drafts, reuse and new repos. `photos.tsx` also serves replies. `loops.tsx` handles loops, recent starts and the queue, and `loopedit.tsx` the editor for a loop's settings and for templates.
- `promptcard.tsx` shows a prompt Hagos wrote as a card in Chat; the hub makes the card (`cmd/hagos/chatcard.go`). `richtext.tsx` turns the Markdown of a message into React nodes, and `media.tsx` shows its pictures, video and sound (`GET media`, `internal/phone/media.go`).
- `workstream.tsx` is the page of a workstream (`#w/<name>`): the chat with the lead (`useChat` and `Reply` from `terminal.tsx`, `ChatView`), and as the other tab its plan with your go, the pieces and the repos. The lead's own page can open over it, so the two have their own ids, and share the draft. Its card in the list is in `agents.tsx`. An older hub sends no `workstreams`, and then there is no card. `newstream.tsx` starts one: the goal, and the repos as chips (`POST workstreams/repos`). The button for it shows when the state has `newWorkstream`. It also has the sheet that changes the repos of one that is there (`workstreams/<name>/repos`, when the state has `changeRepos`), with the same chips.
- `diff.tsx` is the Diff page of an agent (`GET diff`, `POST comments`, `internal/phone/diff.go`), and `diffnotes.ts` keeps your comments on the phone and finds their lines again. `diffview.ts` is the start of `diff.js`, and `difflib.ts` loads it. `diff.js` uses the page's own React (`window.hagosReact`), and `build.mjs` leaves out Shiki: the library colours code with its other highlighter. So when you update `@pierre/diffs`, look at a diff with code in it. Both files have the hash of the sources, and the page refuses a `diff.js` from another build.
- `usage.tsx` shows the plan limits (`api/usage`), as the Mac app does.
- `agents.tsx`, `terminal.tsx`, `chat.tsx`, `reader.tsx` and `github.tsx` show agents, the agent page with its Terminal and Chat tabs, PRs, the merged archive and issues. `merge.tsx` is the merge button on the PR page. `clean.tsx` is **Clean up** in the dashboard's ⋯ menu. Treat screen lines, chat messages and PR bodies as untrusted, including when read from a cache.
