package config

import (
	"fmt"
	"reflect"
	"strings"

	"github.com/BurntSushi/toml"
	"github.com/haplydev/hagos/internal/githubapp"
)

// Format prints a Config as readable TOML: one list item per line and
// multi-line text as literal multi-line strings. Empty values are left out.
func Format(cfg Config) string {
	var top, tables strings.Builder
	v := reflect.ValueOf(cfg)
	for i := 0; i < v.NumField(); i++ {
		key, _, _ := strings.Cut(v.Type().Field(i).Tag.Get("toml"), ",")
		// self_review and these are on unless set: false is the value to
		// show.
		quietOn := key == "mise" || key == "pull_on_merge" || key == "auto_review_fixes"
		defaultOn := key == "self_review" || quietOn
		if quietOn && v.Field(i).Bool() {
			continue
		}
		if key == "" || key == "-" || v.Field(i).IsZero() && !defaultOn {
			continue
		}
		switch val := v.Field(i).Interface().(type) {
		case string:
			if key == "auto_ship" && val != "draft" {
				fmt.Fprintf(&top, "%s = %s\n", key, val) // a bool
				continue
			}
			fmt.Fprintf(&top, "%s = %s\n", key, TOMLString(val))
		case int, bool:
			fmt.Fprintf(&top, "%s = %v\n", key, val)
		case []string:
			if len(val) == 0 {
				continue
			}
			if len(val) == 1 && len(val[0]) < 60 {
				fmt.Fprintf(&top, "%s = [%s]\n", key, TOMLString(val[0]))
				continue
			}
			fmt.Fprintf(&top, "%s = [\n", key)
			for _, item := range val {
				fmt.Fprintf(&top, "  %s,\n", TOMLString(item))
			}
			top.WriteString("]\n")
		case githubapp.Config:
			fmt.Fprintf(&tables, "\n[github_app]\nid = %d\nslug = %s\n", val.ID, TOMLString(val.Slug))
		case VoiceConfig:
			tables.WriteString(formatVoice(val))
		case map[string]int:
			if len(val) == 0 {
				continue
			}
			fmt.Fprintf(&tables, "\n[%s]\n", key)
			for _, k := range SortedKeys(val) {
				fmt.Fprintf(&tables, "%s = %d\n", TOMLKey(k), val[k])
			}
		case map[string]string:
			if len(val) == 0 {
				continue
			}
			fmt.Fprintf(&tables, "\n[%s]\n", key)
			for _, k := range SortedKeys(val) {
				fmt.Fprintf(&tables, "%s = %s\n", TOMLKey(k), TOMLString(val[k]))
			}
		}
	}
	return top.String() + tables.String()
}

// TOMLString formats s as a TOML string literal.
func TOMLString(s string) string {
	if strings.Contains(s, "\n") && !strings.Contains(s, "'''") {
		return "'''\n" + s + "'''"
	}
	var b strings.Builder
	_ = toml.NewEncoder(&b).Encode(map[string]string{"v": s})
	return strings.TrimSpace(strings.TrimPrefix(b.String(), "v = "))
}

// TOMLKey quotes k as a TOML key if it contains non-bare characters.
func TOMLKey(k string) string {
	for _, r := range k {
		if !(r == '_' || r == '-' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9') {
			return TOMLString(k)
		}
	}
	return k
}
