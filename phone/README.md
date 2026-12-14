# Phone app

The browser, Home Screen app and iOS web view all load the same page. Edit the React components and styles in `src/`. From this directory, with Node and the pnpm version in `package.json`, run

```sh
pnpm install --frozen-lockfile
pnpm format
pnpm build
cd ..
go test ./internal/phone
```

Commit `phone/index.html` with the source changes. The build type-checks the app and bundles the code and CSS into that one file. CI rebuilds it with the frozen lockfile and compares the bytes with the committed page. The Go tests check its source fingerprint and exercise the built page in headless Chrome against fake hubs. The regular Go build, release and watch service need no JS toolchain.

Keep static assets such as icons at the top level of `phone/` and include them in the `go:embed` list in `phone.go`. Run `go test . -run TestPhoneAssetsEmbedded` from the repo root to check the list. The page loads over the tailnet without a CDN. On reload, the browser can revalidate its private copy against the hub's ETag.

- `main.tsx` mounts the dashboard. `navigation.tsx` handles hash links and back gestures. `platform.ts` owns the iOS bridge and visual viewport.
- `api.ts` handles timeouts, polling and cancellation. Keep requests relative to the hub. Only poll a visible page.
- `composer.tsx` handles new work, drafts, reuse and new repos. `photos.tsx` also serves replies. `loops.tsx` handles loops and recent starts.
- `agents.tsx`, `terminal.tsx`, `reader.tsx` and `github.tsx` show agents, terminal screens, PRs, the merged archive and issues. Treat screen lines and PR bodies as untrusted, including when read from a cache.
