// Package hagos holds the files from this repo that are built into the hagos
// command (cmd/hagos). It is in the root because go:embed cannot read files
// outside its own folder.
package hagos

import "embed"

// ExampleConfig is examples/config.toml, the full commented config.
//
//go:embed examples/config.toml
var ExampleConfig string

// HerdrPRStatusScript is herdr/hagos-pr-status.sh, which hagos setup installs.
//
//go:embed herdr/hagos-pr-status.sh
var HerdrPRStatusScript []byte

// HerdrDestroyScript is herdr/hagos-destroy.sh, which hagos setup installs.
//
//go:embed herdr/hagos-destroy.sh
var HerdrDestroyScript []byte

// HerdrConfigExample is herdr/config.toml, the example Herdr config.
//
//go:embed herdr/config.toml
var HerdrConfigExample string

// PhoneFiles are the phone app's web files (phone/). List new ones here.
//
//go:embed phone/index.html phone/call.html phone/diff.js phone/diff.LICENSES.txt phone/icon-*.png phone/manifest.webmanifest phone/sw.js
var PhoneFiles embed.FS

// ClaudeMods are the Claude Code mods (claude-plugin/): every session draws
// reviews as a card (hagos-review) and uploaded photos under the prompt that
// names them (hagos-photos), and in a worktree /hagos destroy runs hagos
// destroy without the model (hagos-destroy). Not the tests, and not the types
// folder, which is made on your machine for the editor.
//
//go:embed claude-plugin/.claude-plugin/marketplace.json claude-plugin/*/.claude-plugin/plugin.json
//go:embed claude-plugin/*/hooks claude-plugin/*/README.md claude-plugin/*/tsconfig.json
var ClaudeMods embed.FS

// SkillText is the Hagos skill. It tells Claude inside Hagos worktrees what
// it can do for you (destroy itself, ship, review, dev). Hagos keeps it
// installed in ~/.claude/skills/hagos and up to date with this build.
//
//go:embed skill/SKILL.md
var SkillText string

// ExtensionText is the Hagos extension. It gives harnesses that take one (pi)
// a /destroy command that runs hagos destroy without asking the model. Claude
// Code gets /hagos destroy from the hagos-destroy mod (hagos setup).
//
//go:embed pi-extension/hagos.ts
var ExtensionText string
