package config

import (
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"
)

// ValidTOML checks that text parses as TOML.
func ValidTOML(text string) error {
	var v map[string]any
	_, err := toml.Decode(text, &v)
	return err
}

// WriteTOML validates text as TOML, saves a .bak copy of any existing file,
// and writes text to path.
func WriteTOML(path, text string) error {
	if err := ValidTOML(text); err != nil {
		return fmt.Errorf("not written: the result for %s would not be valid TOML (%v). This is a bug in Hagos", Tilde(path), err)
	}
	if old, err := os.ReadFile(path); err == nil && len(old) > 0 {
		if err := os.WriteFile(path+".bak", old, 0o644); err != nil {
			return err
		}
	}
	return os.WriteFile(path, []byte(text), 0o644)
}

var tableHeader = regexp.MustCompile(`(?m)^\s*\[\[?\s*([^\]]+?)\s*\]\]?\s*$`)

// HeaderLocs finds table headers like tableHeader.FindAllStringSubmatchIndex,
// but skips lines inside strings: a [files] entry often holds a whole file,
// and its "[env]" line is not a header.
func HeaderLocs(text string) [][]int {
	strs := StringRanges(text)
	var locs [][]int
	for _, loc := range tableHeader.FindAllStringSubmatchIndex(text, -1) {
		if !InString(strs, loc[0]+strings.Index(text[loc[0]:], "[")) {
			locs = append(locs, loc)
		}
	}
	return locs
}

// ReplaceHeaders replaces table headers outside string literals.
func ReplaceHeaders(text string, f func(h, key string) string) string {
	var b strings.Builder
	last := 0
	for _, loc := range HeaderLocs(text) {
		b.WriteString(text[last:loc[0]])
		b.WriteString(f(text[loc[0]:loc[1]], text[loc[2]:loc[3]]))
		last = loc[1]
	}
	return b.String() + text[last:]
}

// StringRanges finds where the TOML strings in text are, as [start, end).
func StringRanges(text string) [][2]int {
	var ranges [][2]int
	for i := 0; i < len(text); {
		switch c := text[i]; {
		case c == '#':
			j := strings.IndexByte(text[i:], '\n')
			if j < 0 {
				return ranges
			}
			i += j
		case strings.HasPrefix(text[i:], `"""`) || strings.HasPrefix(text[i:], `'''`):
			q, j := text[i:i+3], i+3
			for {
				k := strings.Index(text[j:], q)
				if k < 0 {
					j = len(text)
					break
				}
				if j += k; q == `"""` && escaped(text, j) {
					j++
					continue
				}
				// Up to two quotes right before the closing ones belong to the string.
				for n := 0; n < 2 && j+3 < len(text) && text[j+3] == q[0]; n++ {
					j++
				}
				j += 3
				break
			}
			ranges = append(ranges, [2]int{i, j})
			i = j
		case c == '"' || c == '\'':
			j := i + 1
			for j < len(text) && text[j] != c && text[j] != '\n' {
				if c == '"' && text[j] == '\\' {
					j++
				}
				j++
			}
			ranges = append(ranges, [2]int{i, j + 1})
			i = j + 1
		default:
			i++
		}
	}
	return ranges
}

// escaped reports whether text[i] comes after an odd number of backslashes.
func escaped(text string, i int) bool {
	n := 0
	for i-n > 0 && text[i-n-1] == '\\' {
		n++
	}
	return n%2 == 1
}

// InString reports whether byte offset i falls inside any of ranges.
func InString(ranges [][2]int, i int) bool {
	for _, r := range ranges {
		if i >= r[0] && i < r[1] {
			return true
		}
	}
	return false
}

// SectionBounds finds [repos.<name>] and its sub-tables in config text,
// including the comment lines right above it.
func SectionBounds(text, name string) (start, end int, ok bool) {
	return TableBounds(text, "repos."+TOMLKey(name))
}

// KeyParts splits a dotted TOML key into its parts, keeping quoted parts
// whole: repos."hagos.dev".ports is repos, hagos.dev, ports.
func KeyParts(key string) []string {
	var parts []string
	var b strings.Builder
	var quote byte
	for i := 0; i < len(key); i++ {
		switch c := key[i]; {
		case quote == '"' && c == '\\' && i+1 < len(key):
			i++
			b.WriteByte(key[i])
		case quote != 0 && c == quote:
			quote = 0
		case quote != 0:
			b.WriteByte(c)
		case c == '"' || c == '\'':
			quote = c
		case c == '.':
			parts = append(parts, b.String())
			b.Reset()
		case c != ' ' && c != '\t':
			b.WriteByte(c)
		}
	}
	return append(parts, b.String())
}

// underTable reports whether header key is the table prefix or one of
// its subtables (both as KeyParts).
func underTable(key, prefix []string) bool {
	return len(key) >= len(prefix) && slices.Equal(key[:len(prefix)], prefix)
}

// TableBounds finds the [prefix] table and its subtables in text. Keys are
// compared by their parts, so [repos."hagos.dev"] is not under [repos.hagos].
func TableBounds(text, prefix string) (start, end int, ok bool) {
	want := KeyParts(prefix)
	locs := HeaderLocs(text)
	for i, loc := range locs {
		if !slices.Equal(KeyParts(text[loc[2]:loc[3]]), want) {
			continue
		}
		// The match can take blank lines above the header along; start at its line.
		start, end = strings.LastIndex(text[:loc[0]+strings.Index(text[loc[0]:], "[")], "\n")+1, len(text)
		for _, next := range locs[i+1:] {
			if !underTable(KeyParts(text[next[2]:next[3]]), want) {
				end = next[0]
				break
			}
		}
		// Take comment lines directly above the header along.
		for start > 0 {
			prev := strings.LastIndex(text[:start-1], "\n") + 1
			if !strings.HasPrefix(strings.TrimSpace(text[prev:start]), "#") {
				break
			}
			start = prev
		}
		// Comments at the end belong to whatever table comes next.
		body := strings.TrimRight(text[start:end], "\n ")
		for {
			last := strings.LastIndex(body, "\n")
			if last < 0 || !strings.HasPrefix(strings.TrimSpace(body[last+1:]), "#") {
				break
			}
			body = strings.TrimRight(body[:last], "\n ")
		}
		return start, start + len(body), true
	}
	return 0, 0, false
}

// RepoSection returns the [repos.<name>] section from text, or "".
func RepoSection(text, name string) string {
	if s, e, ok := SectionBounds(text, name); ok {
		return text[s:e]
	}
	return ""
}

// ReplaceSection replaces or appends [repos.<name>] in text.
func ReplaceSection(text, name, section string) string {
	return ReplaceTable(text, "repos."+TOMLKey(name), section)
}

// ReplaceTable puts section in place of the [prefix] table, or at the end.
func ReplaceTable(text, prefix, section string) string {
	section = strings.TrimRight(section, "\n")
	if s, e, ok := TableBounds(text, prefix); ok {
		return text[:s] + section + text[e:]
	}
	if strings.TrimSpace(text) == "" {
		return section + "\n"
	}
	return strings.TrimRight(text, "\n") + "\n\n" + section + "\n"
}

// RemoveSection removes [repos.<name>] and its subtables from text.
func RemoveSection(text, name string) string {
	return RemoveTable(text, "repos."+TOMLKey(name))
}

// RemoveTable takes the [prefix] table and its subtables out of text.
func RemoveTable(text, prefix string) string {
	s, e, ok := TableBounds(text, prefix)
	if !ok {
		return text
	}
	before, after := strings.TrimRight(text[:s], "\n"), strings.TrimLeft(text[e:], "\n")
	switch {
	case before == "":
		return after
	case after == "":
		return before + "\n"
	}
	return before + "\n\n" + after
}

// SectionNames lists the repo names with [repos.<name>] sections in text.
func SectionNames(text string) []string {
	var names []string
	seen := map[string]bool{}
	for _, loc := range HeaderLocs(text) {
		parts := KeyParts(text[loc[2]:loc[3]])
		if len(parts) >= 2 && parts[0] == "repos" && !seen[parts[1]] {
			seen[parts[1]] = true
			names = append(names, parts[1])
		}
	}
	return names
}

// ToLocal turns a [repos.<name>] section into a stand-alone hagos.toml.
func ToLocal(section, name string) string {
	prefix := []string{"repos", name}
	return ReplaceHeaders(section, func(h, key string) string {
		parts := KeyParts(key)
		switch {
		case slices.Equal(parts, prefix):
			return keepSpace(h, "# hagos config for "+name)
		case underTable(parts, prefix):
			rest := parts[len(prefix):]
			for i, p := range rest {
				rest[i] = TOMLKey(p)
			}
			return keepSpace(h, "["+strings.Join(rest, ".")+"]")
		}
		return h
	})
}

// FromLocal turns a stand-alone hagos.toml into a [repos.<name>] section.
func FromLocal(text, name string) string {
	prefix := "repos." + TOMLKey(name)
	text = strings.Replace(text, "# hagos config for "+name+"\n", "", 1)
	text = ReplaceHeaders(text, func(h, key string) string {
		return strings.Replace(h, key, prefix+"."+key, 1)
	})
	return "[" + prefix + "]\n" + strings.TrimLeft(text, "\n")
}

// keepSpace swaps the header in a tableHeader match for repl, keeping the
// blank lines the match took along around it.
func keepSpace(h, repl string) string {
	start, end := strings.Index(h, "["), strings.LastIndex(h, "]")+1
	return h[:start] + repl + h[end:]
}

// Statements splits TOML text into its lines, but keeps a value that goes
// over more lines (a multi-line string, an array) in one piece with the
// key it belongs to. Joined with "\n" they are text again.
func Statements(text string) []string {
	strs := StringRanges(text)
	var out []string
	start, depth := 0, 0
	for i := 0; i < len(text); i++ {
		switch c := text[i]; {
		case InString(strs, i):
		case c == '#':
			if j := strings.IndexByte(text[i:], '\n'); j >= 0 {
				i += j - 1
			} else {
				i = len(text)
			}
		case c == '[' || c == '{':
			depth++
		case c == ']' || c == '}':
			depth = max(depth-1, 0)
		case c == '\n' && depth == 0:
			out = append(out, text[start:i])
			start = i + 1
		}
	}
	return append(out, text[start:])
}

// SetKeys sets keys in body: the key = value lines of one table, or of a
// template's settings. set holds TOML values, like `"2h"` or `["09:00"]`,
// by key; "" takes the key out. A key body has changes in place, so the
// comments around it and at the end of its line stay; a new key goes
// after the last one, before any [table] in body.
func SetKeys(body string, set [][2]string) string {
	value := map[string]string{}
	for _, kv := range set {
		value[kv[0]] = kv[1]
	}
	var out []string
	done := map[string]bool{}
	at := -1 // where new keys go
	parts := Statements(body)
	for i, part := range parts {
		trim := strings.TrimSpace(part)
		if strings.HasPrefix(trim, "[") {
			if at < 0 {
				at = len(out)
			}
			out = append(out, parts[i:]...)
			break
		}
		key, _, ok := strings.Cut(part, "=")
		key = strings.TrimSpace(key)
		v, change := value[key]
		switch {
		case !ok || strings.HasPrefix(trim, "#"):
			out = append(out, part)
			continue
		case !change:
			out = append(out, part)
		case v == "":
			done[key] = true
			continue
		default:
			done[key] = true
			out = append(out, key+" = "+v+lineComment(part))
		}
		at = len(out)
	}
	if at < 0 {
		at = len(out)
		for at > 0 && strings.TrimSpace(out[at-1]) == "" {
			at--
		}
	}
	var add []string
	for _, kv := range set {
		if kv[1] != "" && !done[kv[0]] {
			add = append(add, kv[0]+" = "+kv[1])
			done[kv[0]] = true
		}
	}
	return strings.Join(slices.Insert(out, at, add...), "\n")
}

// lineComment is the comment after the value of key = value statement
// part, with a space before it, or "". Comments inside a multi-line array
// go with the old value.
func lineComment(part string) string {
	strs := StringRanges(part)
	depth := 0
	for i := strings.IndexByte(part, '=') + 1; i < len(part); i++ {
		switch c := part[i]; {
		case InString(strs, i):
		case c == '#' && depth == 0:
			return " " + part[i:]
		case c == '#':
			j := strings.IndexByte(part[i:], '\n')
			if j < 0 {
				return ""
			}
			i += j
		case c == '[' || c == '{':
			depth++
		case c == ']' || c == '}':
			depth = max(depth-1, 0)
		}
	}
	return ""
}

// SetTableKeys sets keys in the [table] table of text, like SetKeys. A
// table text does not have goes after [parent] and its subtables, or at
// the end.
func SetTableKeys(text, table, parent string, set [][2]string) string {
	s, e, ok := TableBounds(text, table)
	if !ok {
		section := strings.TrimRight("["+table+"]\n"+SetKeys("", set), "\n")
		if _, pe, ok := TableBounds(text, parent); ok {
			if rest := text[pe:]; strings.TrimSpace(rest) != "" {
				return text[:pe] + "\n\n" + section + rest
			}
			return text[:pe] + "\n\n" + section + "\n"
		}
		return ReplaceTable(text, table, section)
	}
	// The header match can take blank lines below it along.
	sec := text[s:e]
	h := HeaderLocs(sec)[0][1]
	head, body := strings.TrimRight(sec[:h], "\n"), strings.TrimLeft(sec[h:], "\n")
	return text[:s] + strings.TrimRight(head+"\n"+SetKeys(body, set), "\n") + text[e:]
}
