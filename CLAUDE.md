Run `make check` before you push or run `hagos ship`. It runs the same checks as CI (gofmt, vet, go fix, gopls, tests). Fix everything it reports first.

## Notes on this repo

- The website is https://hagos.dev. Its files are in `site/`.
- The pool scripts in `examples/pools/` are examples. The user's hub runs its own copies in `~/.config/hagos/pools/`, which do not change with the repo. When you change a script and test it on a real pool, copy it there (`cp examples/pools/<file> ~/.config/hagos/pools/`), and say so. Per-hub settings (which Hetzner project: `HCLOUD_CONTEXT`, `MODAL_REGION`, the pool's size) are in the hub's `~/.config/hagos/config.toml`, not in the scripts.
