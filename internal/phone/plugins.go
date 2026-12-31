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
	Version   string        `json:"version,omitempty"`
	Fields    []pluginField `json:"fields,omitempty"`
}

type pluginField struct {
	Key     string `json:"key"`
	Label   string `json:"label"`
	Kind    string `json:"kind"`
	Default string `json:"default"`
	Value   string `json:"value,omitempty"`
}

// Only offer settings we can validate in both directions. A command
// override may be a different program with different keys.
func pluginFields(name string, table map[string]any) []pluginField {
	if _, custom := table["command"]; custom {
		return nil
	}
	switch name {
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

func settingsForPlugin(p Plugin, table map[string]any) pluginSettings {
	s := pluginSettings{Plugin: p}
	if table == nil || p.Invalid {
		return s
	}

	on, ok := table["on"].(bool)
	if !ok && table["on"] != nil {
		s.Invalid = true
		return s
	}
	s.On = new(!ok || on)

	mac := hmac.New(sha256.New, pluginVersionKey)
	if err := json.NewEncoder(mac).Encode([]any{p.Name, table}); err != nil {
		s.Invalid = true
		return s
	}
	s.Version = fmt.Sprintf("%x", mac.Sum(nil))
	s.Fields = pluginFields(p.Name, table)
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
	case "times", "days":
		items, ok := raw.([]any)
		if !ok || len(items) == 0 {
			return ok
		}
		var values []string
		for _, item := range items {
			text, ok := item.(string)
			if !ok || strings.Contains(text, ",") || strings.TrimSpace(text) != text {
				return false
			}
			values = append(values, text)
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
	case "times", "days":
		var items []any
		var quoted []string
		for part := range strings.SplitSeq(text, ",") {
			value := strings.TrimSpace(part)
			if f.Kind == "times" {
				if _, err := time.Parse("15:04", value); err != nil {
					return nil, "", errors.New("enter times like 07:00, 14:30")
				}
			} else if !slices.Contains([]string{"mon", "tue", "wed", "thu", "fri", "sat", "sun"}, value) {
				return nil, "", errors.New("choose days of the week")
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
	if s.Invalid || s.On == nil {
		return errors.New("check the plugin in config.toml on the hub first")
	}
	if s.Version != body.Version {
		return errConfigChanged
	}

	var set [][2]string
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
			list = append(list, settingsForPlugin(p, tables[p.Name]))
		} else if p.Name == name {
			return nil, e.savePlugin(settingsForPlugin(p, tables[name]), tables[name], body)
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
