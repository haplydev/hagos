package config

import (
	"bytes"
	"fmt"
	"reflect"
	"strings"

	"github.com/BurntSushi/toml"
)

// hubOnly are the top-level keys of a home config that only the machine
// whose own config.toml has them uses: plugins (each machine would start
// the same work, and an ntfy topic_url lets anyone read your
// notifications), the local GitHub App, voice calls, pools (their commands hold cloud tokens), repo routes and the API
// address. Load drops them from hub.toml, and ExportText leaves them out.
var hubOnly = map[string]bool{"github_app": true, "voice": true, "plugins": true, "repo_routes": true, "pools": true, "api_listen": true}

// exportKeys are the top-level keys ExportText passes on: the settings
// Config has, but not hubOnly ones.
var exportKeys = func() map[string]bool {
	keys := map[string]bool{"repos": true}
	t := reflect.TypeFor[Config]()
	for field := range t.Fields() {
		key, _, _ := strings.Cut(field.Tag.Get("toml"), ",")
		if key != "" && key != "-" && !hubOnly[key] {
			keys[key] = true
		}
	}
	return keys
}()

// ExportText is home config text (HomeText) as a hub gives it to a machine.
// It is made from the parsed settings, not cut out of the text, so how the
// text is laid out (dotted keys, inline tables, a repo's tables apart from
// each other) cannot carry anything along: only the keys of Config that are
// not hubOnly, and the [repos.<name>] tables that keep says yes to. keep
// gets an error for a repo it cannot tell about and must say no then.
// Comments do not go along.
func ExportText(text string, keep func(repo string) bool) (string, error) {
	var raw map[string]any
	if _, err := toml.Decode(text, &raw); err != nil {
		return "", err
	}
	out := map[string]any{}
	for k, v := range raw {
		if exportKeys[k] {
			out[k] = v
		}
	}
	if r, ok := out["repos"]; ok {
		repos, ok := r.(map[string]any)
		if !ok {
			return "", fmt.Errorf("repos is not a table")
		}
		kept := map[string]any{}
		for name, v := range repos {
			if keep(name) {
				kept[name] = v
			}
		}
		delete(out, "repos")
		if len(kept) > 0 {
			out["repos"] = kept
		}
	}
	var b bytes.Buffer
	if err := toml.NewEncoder(&b).Encode(out); err != nil {
		return "", err
	}
	return b.String(), nil
}
