package phone

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/git"
)

// Plugin is the part of the inventory the browser may see. Never send
// paths, commands, hook output or a plugin's raw config to the app.
type Plugin struct {
	Name      string `json:"name"`
	About     string `json:"about,omitempty"`
	State     string `json:"state"`
	Installed bool   `json:"installed"`
	Invalid   bool   `json:"invalid,omitempty"`
}

type pluginSettings struct {
	Plugin
	On        *bool         `json:"on,omitempty"` // nil if not configured or unreadable
	BadFields bool          `json:"badFields,omitempty"`
	Version   string        `json:"version,omitempty"` // also for first setup, when the app can do it
	Fields    []pluginField `json:"fields,omitempty"`
}

type pluginField struct {
	Key         string            `json:"key"`
	Label       string            `json:"label"`
	Kind        string            `json:"kind"`
	Default     string            `json:"default"`
	Value       string            `json:"value,omitempty"`
	Choices     map[string]string `json:"choices,omitempty"`     // repo name to owner/name
	Unavailable bool              `json:"unavailable,omitempty"` // saved selection needs replacing
}

// Allow first setup only for bundled plugins that work with defaults or
// whose required settings the app can collect. Others need setup on the hub.
func canSetUpPlugin(name string) bool {
	switch name {
	case "ask", "autopilot", "budget", "digest", "inbox", "lessons", "renovate", "whiteboard":
		return true
	}
	return false
}

// Renovate looks up the short name from hagos repos and takes the first
// match. Count every checkout, even two with the same owner/name.
func pluginRepos(cfg config.Config) map[string]string {
	choices := map[string]string{}
	seen := map[string]bool{}
	for _, repo := range config.WorkRepos(cfg) {
		name := repo.Name
		if seen[name] || strings.TrimSpace(name) != name || strings.ContainsAny(name, ",\r\n") {
			delete(choices, name)
			continue
		}
		seen[name] = true
		choices[name] = git.OwnerName(repo.Path)
	}
	return choices
}

// Only offer settings we can validate in both directions. A command
// override may be a different program with different keys.
func (e *configEdit) pluginFields(name string, table map[string]any) []pluginField {
	if _, custom := table["command"]; custom {
		return nil
	}
	switch name {
	case "renovate":
		return []pluginField{
			{Key: "repos", Label: "Repositories", Kind: "repos", Choices: pluginRepos(e.cfg)},
			{Key: "approve", Label: "Approve eligible Renovate PRs", Kind: "toggle", Default: "false"},
			{Key: "release_notes", Label: "Comment on release notes", Kind: "toggle", Default: "false"},
			{Key: "review_requests", Label: "Start agents for review requests", Kind: "toggle", Default: "false"},
		}
	case "digest":
		return []pluginField{
			{Key: "at", Label: "Times of day", Kind: "times", Default: "07:00"},
			{Key: "days", Label: "Days", Kind: "days", Default: "Every day"},
		}
	case "budget":
		return []pluginField{
			{Key: "pause_at", Label: "Pause loops at (%)", Kind: "percent", Default: "80"},
			{Key: "max_worktree_usd", Label: "Cost alert per worktree (USD)", Kind: "cost", Default: "0 (off)"},
		}
	}
	return nil
}

// Bind a save to this plugin, including changes to hidden settings such as
// its command. A private key keeps the revision from revealing those values.
var pluginVersionKey = []byte(rand.Text())

func (e *configEdit) settingsForPlugin(p Plugin, table map[string]any) pluginSettings {
	s := pluginSettings{Plugin: p}
	if p.Invalid || table == nil && (!p.Installed || !canSetUpPlugin(p.Name)) {
		return s
	}

	on, ok := table["on"].(bool)
	if !ok && table["on"] != nil {
		s.Invalid = true
		return s
	}
	if table != nil {
		s.On = new(!ok || on)
	}

	// Bind Renovate to the choices too. A different owner can now have
	// the only checkout with the short name the user picked.
	s.Fields = e.pluginFields(p.Name, table)
	mac := hmac.New(sha256.New, pluginVersionKey)
	if err := json.NewEncoder(mac).Encode([]any{p.Name, table, s.Fields}); err != nil {
		s.Invalid = true
		return s
	}
	s.Version = fmt.Sprintf("%x", mac.Sum(nil))
	for i := range s.Fields {
		f := &s.Fields[i]
		if raw := table[f.Key]; raw != nil && !f.read(raw) {
			// The value may be private. Still allow turning the plugin off.
			s.Fields = nil
			s.BadFields = true
			break
		}
	}
	return s
}

func (f *pluginField) read(raw any) bool {
	switch f.Kind {
	case "toggle":
		b, ok := raw.(bool)
		if !ok {
			return false
		}
		f.Value = strconv.FormatBool(b)
	case "times", "days", "repos":
		items, ok := raw.([]any)
		if !ok || len(items) == 0 {
			return ok
		}
		var values []string
		for _, item := range items {
			text, ok := item.(string)
			if f.Kind == "repos" && ok && f.Choices[text] == "" {
				// Never echo an unknown config value. Let the user replace
				// the list if a repo was removed or became ambiguous.
				f.Unavailable = true
				continue
			}
			if !ok || strings.Contains(text, ",") || strings.TrimSpace(text) != text {
				return false
			}
			values = append(values, text)
		}
		if f.Unavailable {
			return true
		}
		f.Value = strings.Join(values, ", ")
	case "percent", "cost":
		switch raw.(type) {
		case int64, float64:
			f.Value = fmt.Sprint(raw)
		default:
			return false
		}
	}
	_, _, err := f.parse(f.Value)
	return err == nil
}

// parse returns the value as decoded from TOML and its literal for SetTableKeys.
func (f pluginField) parse(text string) (any, string, error) {
	switch f.Kind {
	case "toggle":
		if text != "true" && text != "false" {
			return nil, "", errors.New("choose on or off")
		}
		return text == "true", text, nil
	case "times", "days", "repos":
		var items []any
		var quoted []string
		seen := map[string]bool{}
		for part := range strings.SplitSeq(text, ",") {
			value := strings.TrimSpace(part)
			switch f.Kind {
			case "repos":
				if f.Choices[value] == "" || seen[value] {
					return nil, "", errors.New("pick each repo once from the list on this hub")
				}
				seen[value] = true
			case "times":
				if _, err := time.Parse("15:04", value); err != nil {
					return nil, "", errors.New("enter times like 07:00, 14:30")
				}
			case "days":
				if !slices.Contains([]string{"mon", "tue", "wed", "thu", "fri", "sat", "sun"}, value) {
					return nil, "", errors.New("choose days of the week")
				}
			}
			items = append(items, value)
			quoted = append(quoted, config.TOMLString(value))
		}
		return items, "[" + strings.Join(quoted, ", ") + "]", nil
	case "percent", "cost":
		n, err := strconv.ParseFloat(text, 64)
		if err != nil || math.IsInf(n, 0) || math.IsNaN(n) || n < 0 || f.Kind == "percent" && n > 100 {
			if f.Kind == "percent" {
				return nil, "", errors.New("enter a percentage from 0 to 100")
			}
			return nil, "", errors.New("enter a cost of zero or more")
		}
		lit := strconv.FormatFloat(n, 'g', -1, 64)
		if whole, err := strconv.ParseInt(lit, 10, 64); err == nil {
			return whole, lit, nil
		}
		return n, lit, nil
	}
	return nil, "", errors.New("unknown plugin setting")
}

func (e *configEdit) savePlugin(s pluginSettings, table map[string]any, body configUpdate) error {
	if s.Version == "" {
		return errors.New("check the plugin in config.toml on the hub first")
	}
	if s.Version != body.Version {
		return errConfigChanged
	}

	var set [][2]string
	if table == nil {
		plugins, _ := e.raw["plugins"].(map[string]any)
		if plugins == nil {
			plugins = map[string]any{}
			e.raw["plugins"] = plugins
		}
		table = map[string]any{}
		plugins[s.Name] = table
		// A new section defaults to on in TOML. Editing fields alone
		// must never start a plugin.
		if _, ok := body.Changes["on"]; !ok {
			table["on"] = false
			set = append(set, [2]string{"on", "false"})
		}
	}

	for _, key := range config.SortedKeys(body.Changes) {
		value := body.Changes[key]
		if key == "on" {
			if value == nil || (*value != "true" && *value != "false") {
				return errors.New("choose on or off")
			}
			if *value == "true" && !s.Installed {
				return errors.New("install this plugin on the hub first")
			}
			if *value == "true" && s.BadFields {
				return errors.New("fix the plugin settings on the hub before turning it on")
			}
			table[key] = *value == "true"
			set = append(set, [2]string{key, *value})
			continue
		}

		i := slices.IndexFunc(s.Fields, func(f pluginField) bool { return f.Key == key })
		if i < 0 {
			return errors.New("the app cannot change this plugin setting")
		}
		if value == nil {
			delete(table, key)
			set = append(set, [2]string{key, ""})
			continue
		}
		v, lit, err := s.Fields[i].parse(*value)
		if err != nil {
			return err
		}
		table[key] = v
		set = append(set, [2]string{key, lit})
	}
	for _, f := range s.Fields {
		if f.Kind == "repos" && table["on"] != false {
			repos, _ := table[f.Key].([]any)
			if len(repos) == 0 || f.Unavailable && body.Changes[f.Key] == nil {
				return errors.New("choose at least one repo on this hub before enabling Renovate")
			}
		}
	}
	return e.write(config.SetTableKeys(e.text, "plugins."+s.Name, "plugins", set))
}

func (rm *Server) editPlugins(name string, body configUpdate) ([]pluginSettings, error) {
	unlock, err := config.LockHome()
	if err != nil {
		return nil, err
	}
	defer unlock()

	e, err := readConfigEdit(&git.Repo{})
	if err != nil {
		return nil, err
	}
	raw, _ := e.raw["plugins"].(map[string]any)
	tables := map[string]map[string]any{}
	for key, value := range raw {
		if table, ok := value.(map[string]any); ok {
			tables[key] = table
		}
	}

	var list []pluginSettings
	for _, p := range rm.deps.Plugins(tables) {
		if body.Changes == nil {
			list = append(list, e.settingsForPlugin(p, tables[p.Name]))
		} else if p.Name == name {
			return nil, e.savePlugin(e.settingsForPlugin(p, tables[name]), tables[name], body)
		}
	}
	if body.Changes != nil {
		return nil, errors.New("no such plugin on the hub")
	}
	return list, nil
}

func (rm *Server) handlePluginConfig(w http.ResponseWriter, r *http.Request) {
	if r.URL.RawQuery != "" {
		http.Error(w, "plugin settings apply only to the hub", http.StatusBadRequest)
		return
	}
	body, ok := readConfigUpdate(w, r)
	if !ok {
		return
	}
	list, err := rm.editPlugins(r.PathValue("plugin"), body)
	switch {
	case errors.Is(err, errConfigChanged):
		http.Error(w, err.Error(), http.StatusConflict)
	case err != nil:
		http.Error(w, err.Error(), http.StatusBadRequest)
	case r.Method == http.MethodPost:
		writeJSON(w, map[string]string{"message": "Saved plugin settings"})
	default:
		writeJSON(w, list)
	}
}
