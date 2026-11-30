package main

import (
	"fmt"
	"reflect"
	"strings"

	"github.com/BurntSushi/toml"
)

// formatConfig prints a Config as readable TOML: one list item per line and
// multi-line text as literal multi-line strings. Empty values are left out.
func formatConfig(cfg Config) string {
	var top, tables strings.Builder
	v := reflect.ValueOf(cfg)
	for i := 0; i < v.NumField(); i++ {
		key, _, _ := strings.Cut(v.Type().Field(i).Tag.Get("toml"), ",")
		// self_review is on unless set: false is the value to show.
		if key == "" || key == "-" || v.Field(i).IsZero() && key != "self_review" {
			continue
		}
		switch val := v.Field(i).Interface().(type) {
		case string:
			if key == "auto_ship" && val != "draft" {
				fmt.Fprintf(&top, "%s = %s\n", key, val) // a bool
				continue
			}
			fmt.Fprintf(&top, "%s = %s\n", key, tomlString(val))
		case int, bool:
			fmt.Fprintf(&top, "%s = %v\n", key, val)
		case []string:
			if len(val) == 0 {
				continue
			}
			if len(val) == 1 && len(val[0]) < 60 {
				fmt.Fprintf(&top, "%s = [%s]\n", key, tomlString(val[0]))
				continue
			}
			fmt.Fprintf(&top, "%s = [\n", key)
			for _, item := range val {
				fmt.Fprintf(&top, "  %s,\n", tomlString(item))
			}
			top.WriteString("]\n")
		case map[string]int:
			if len(val) == 0 {
				continue
			}
			fmt.Fprintf(&tables, "\n[%s]\n", key)
			for _, k := range sortedKeys(val) {
				fmt.Fprintf(&tables, "%s = %d\n", tomlKey(k), val[k])
			}
		case map[string]string:
			if len(val) == 0 {
				continue
			}
			fmt.Fprintf(&tables, "\n[%s]\n", key)
			for _, k := range sortedKeys(val) {
				fmt.Fprintf(&tables, "%s = %s\n", tomlKey(k), tomlString(val[k]))
			}
		}
	}
	return top.String() + tables.String()
}

func tomlString(s string) string {
	if strings.Contains(s, "\n") && !strings.Contains(s, "'''") {
		return "'''\n" + s + "'''"
	}
	var b strings.Builder
	_ = toml.NewEncoder(&b).Encode(map[string]string{"v": s})
	return strings.TrimSpace(strings.TrimPrefix(b.String(), "v = "))
}

func tomlKey(k string) string {
	for _, r := range k {
		if !(r == '_' || r == '-' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9') {
			return tomlString(k)
		}
	}
	return k
}
