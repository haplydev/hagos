package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/haplydev/hagos/internal/harness"
)

// LoopWeekdays are the names days takes, in the order of time.Weekday.
var LoopWeekdays = []string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"}

// LoopConfig is one [repos.<name>.loops.<loop>] section.
type LoopConfig struct {
	Every      string   `toml:"every,omitempty"`       // a duration: 30m, 2h, 24h
	At         []string `toml:"at,omitempty"`          // times of day: ["09:00", "14:00"]
	Days       []string `toml:"days,omitempty"`        // with at: the days it runs: ["sat"] (default: every day)
	Prompt     string   `toml:"prompt,omitempty"`      // what each run does
	PromptFile string   `toml:"prompt_file,omitempty"` // or the prompt from a file (relative to the config folder), which may hold the defaults (see ApplyTemplate)
	Harness    string   `toml:"harness,omitempty"`     // default: the repo's harness
	Model      string   `toml:"model,omitempty"`       // provider/model, like --model (default: the harness's own)
	Effort     string   `toml:"effort,omitempty"`      // how hard it thinks, like --effort
	Machine    string   `toml:"machine,omitempty"`     // the machine or group that runs it (default: default_machine)
	FreeAt     string   `toml:"free_at,omitempty"`     // idle, pr or gone (default: pr, idle for reports)
	MaxOpen    int      `toml:"max_open,omitempty"`    // busy runs (default 1)
	MaxWaiting int      `toml:"max_waiting,omitempty"` // open PRs and unread reports from this loop (default 3)
	Ship       string   `toml:"ship,omitempty"`        // true (default): a ready PR, draft, or false: a report, no PR
	Backoff    bool     `toml:"backoff,omitempty"`     // run less often while it finds nothing
	Check      string   `toml:"check,omitempty"`       // a shell command before each timed run: not exit 0 skips the run
	On         *bool    `toml:"on,omitempty"`          // false turns it off; true turns on a loop of <repo>/hagos.toml

	home    bool            // a home config (hub.toml or config.toml) has it, so it may run
	own     bool            // this machine's own config.toml has it
	mine    map[string]bool // keys a home config set: the repo's hagos.toml does not change them
	set     map[string]bool // keys any config file set: the prompt file's defaults do not change them
	tmplErr string          // the prompt file's defaults cannot be read
	skipped []string        // keys of hub.toml this Hagos does not know: the loop does not run
	under   *LoopConfig     // the loop without this machine's own config (see Inherited)
}

// applyLoops merges [loops.<loop>] key by key, so the home config can turn
// on (and change) a loop the repo's hagos.toml defines. Unlike other
// keys, yours win over the repo's: the repo file only suggests the loop.
func (c *Config) applyLoops(md toml.MetaData, p toml.Primitive) error {
	var loops map[string]map[string]toml.Primitive
	if err := md.PrimitiveDecode(p, &loops); err != nil {
		return err
	}
	if c.Loops == nil {
		c.Loops = map[string]LoopConfig{}
	}
	for _, name := range SortedKeys(loops) {
		if Slugify(name, 30) != name {
			return fmt.Errorf("%s: a loop name is lower case letters, digits and dashes", name)
		}
		l := c.Loops[name]
		// A skipped key may limit the loop (a cap, a guard), so the loop
		// does not run without it: Problem says so.
		skipKey := func(key string) bool {
			if !c.skipUnknown("loops." + name + "." + key) {
				return false
			}
			l.skipped = append(l.skipped, key)
			return true
		}
		if err := l.apply(md, loops[name], c.layer == "local", skipKey); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		if c.layer != "own" {
			// The same keys again, as if this machine's own config had
			// none. The errors were for the apply above to find.
			var u LoopConfig
			if l.under != nil {
				u = *l.under
			}
			_ = u.apply(md, loops[name], c.layer == "local", func(string) bool { return true })
			l.under = &u
		}
		switch c.layer {
		case "hub":
			l.home = true
		case "own":
			l.home, l.own = true, true
		}
		c.Loops[name] = l
	}
	return nil
}

// apply sets the keys raw has. skip, if not nil, tells whether an unknown
// key is skipped instead of an error.
func (l *LoopConfig) apply(md toml.MetaData, raw map[string]toml.Primitive, repoFile bool, skip func(key string) bool) error {
	v := reflect.ValueOf(l).Elem()
	known := map[string]bool{}
	for i := 0; i < v.NumField(); i++ {
		key, _, _ := strings.Cut(v.Type().Field(i).Tag.Get("toml"), ",")
		if key == "" {
			continue
		}
		known[key] = true
		p, ok := raw[key]
		if ok {
			if l.set == nil {
				l.set = map[string]bool{}
			}
			l.set[key] = true
		}
		if !ok || (repoFile && l.mine[key]) {
			continue
		}
		if !repoFile {
			if l.mine == nil {
				l.mine = map[string]bool{}
			}
			l.mine[key] = true
		}
		if key == "ship" { // true / false, or "draft"
			var s any
			if err := md.PrimitiveDecode(p, &s); err != nil {
				return fmt.Errorf("ship: %w", err)
			}
			l.Ship = fmt.Sprint(s)
			continue
		}
		if err := md.PrimitiveDecode(p, v.Field(i).Addr().Interface()); err != nil {
			return fmt.Errorf("%s: %w", key, err)
		}
	}
	for _, k := range SortedKeys(raw) {
		if !known[k] && (skip == nil || !skip(k)) {
			return unknownKey(k)
		}
	}
	return l.Validate()
}

// FrontMatter delimits loop template defaults at the top of a prompt file.
const FrontMatter = "+++"

// SplitFrontMatter splits a prompt file into its defaults and its prompt.
func SplitFrontMatter(text string) (front, prompt string) {
	first, rest, _ := strings.Cut(text, "\n")
	if strings.TrimSpace(first) != FrontMatter {
		return "", text
	}
	for i := 0; i < len(rest); {
		line, _, _ := strings.Cut(rest[i:], "\n")
		if strings.TrimSpace(line) == FrontMatter {
			return rest[:i], strings.TrimPrefix(rest[i+len(line):], "\n")
		}
		i += len(line) + 1
	}
	return "", text // no closing line: all of it is the prompt
}

// PromptPath resolves PromptFile relative to ConfigHome.
func (l LoopConfig) PromptPath() string {
	path := ExpandHome(l.PromptFile)
	if !filepath.IsAbs(path) {
		path = filepath.Join(ConfigHome(), path)
	}
	return path
}

// PromptText reads the configured prompt before Hagos adds the run's
// history and instructions. A prompt file takes precedence over inline text.
func (l LoopConfig) PromptText() (string, error) {
	prompt := l.Prompt
	if l.PromptFile != "" {
		data, err := os.ReadFile(l.PromptPath())
		if err != nil {
			return "", fmt.Errorf("prompt_file: %w", err)
		}
		_, prompt = SplitFrontMatter(string(data))
	}
	return strings.TrimSpace(prompt), nil
}

// ApplyTemplate fills in the keys no config file set from the prompt
// file's defaults. A file that cannot be read is for the run to report.
func (l *LoopConfig) ApplyTemplate() {
	if l.PromptFile == "" {
		return
	}
	data, err := os.ReadFile(l.PromptPath())
	if err != nil {
		return
	}
	front, _ := SplitFrontMatter(string(data))
	if front == "" {
		return
	}
	t, err := ParseLoopTemplate(front)
	if err != nil {
		l.tmplErr = fmt.Sprintf("%s: %v", Tilde(l.PromptPath()), err)
		return
	}
	v, tv := reflect.ValueOf(l).Elem(), reflect.ValueOf(&t).Elem()
	for i := 0; i < v.NumField(); i++ {
		key, _, _ := strings.Cut(v.Type().Field(i).Tag.Get("toml"), ",")
		// every and at are one choice: setting one replaces the template's other.
		if (key == "every" && l.set["at"]) || ((key == "at" || key == "days") && l.set["every"]) {
			continue
		}
		if t.set[key] && !l.set[key] {
			v.Field(i).Set(tv.Field(i))
		}
	}
}

// ParseLoopTemplate reads a prompt file's defaults.
func ParseLoopTemplate(front string) (LoopConfig, error) {
	var t LoopConfig
	var raw map[string]toml.Primitive
	md, err := toml.Decode(front, &raw)
	if err != nil {
		return t, err
	}
	for _, k := range []string{"prompt", "prompt_file", "on"} {
		if _, ok := raw[k]; ok {
			return t, fmt.Errorf("%s belongs in the config, not in the template", k)
		}
	}
	err = t.apply(md, raw, false, nil)
	return t, err
}

// Validate finds values that cannot work. What is missing (a prompt, when to
// run) is for Problem: a loop in hagos.toml may leave that to you.
func (l LoopConfig) Validate() error {
	if l.Every != "" {
		if d, err := time.ParseDuration(l.Every); err != nil || d < time.Minute {
			return fmt.Errorf("every: %q is not a duration of a minute or more (like 30m, 2h, 24h)", l.Every)
		}
	}
	for _, at := range l.At {
		if _, err := time.Parse("15:04", at); err != nil {
			return fmt.Errorf("at: %q is not a time of day like 09:00", at)
		}
	}
	if l.Every != "" && len(l.At) > 0 {
		return errors.New("use every or at, not both")
	}
	for _, day := range l.Days {
		if !slices.Contains(LoopWeekdays, day) {
			return fmt.Errorf("days: %q is not one of %s", day, strings.Join(LoopWeekdays, ", "))
		}
	}
	if !slices.Contains([]string{"", "idle", "pr", "gone"}, l.FreeAt) {
		return fmt.Errorf("free_at: %q is not idle, pr or gone", l.FreeAt)
	}
	if !slices.Contains([]string{"", "draft", "true", "false"}, l.Ship) {
		return fmt.Errorf("ship: %q is not draft, true or false", l.Ship)
	}
	if l.Check != "" && strings.TrimSpace(l.Check) == "" {
		return errors.New("check: an empty command; leave the key out to run every time")
	}
	if l.MaxOpen < 0 || l.MaxWaiting < 0 {
		return errors.New("max_open and max_waiting cannot be negative")
	}
	return nil
}

// HarnessName is the loop's normalized harness, "" for the repo's.
func (l LoopConfig) HarnessName() string { return harness.Name(l.Harness) }

// AgentArgs are the Hagos arguments for the loop's harness, model and effort.
func (l LoopConfig) AgentArgs() []string {
	var args []string
	if h := l.HarnessName(); h != "" {
		args = append(args, "--harness", h)
	}
	if l.Model != "" {
		args = append(args, "--model", l.Model)
	}
	if l.Effort != "" {
		args = append(args, "--effort", l.Effort)
	}
	return args
}

// Inherited is the loop without this machine's own config (config.toml
// and the repo files): what hub.toml and the repo's hagos.toml set, filled
// in from the prompt file's defaults. It is what a key you leave out of
// your own config comes to.
func (l LoopConfig) Inherited() LoopConfig {
	if l.under == nil {
		return LoopConfig{}
	}
	return *l.under
}

// SetElsewhere reports whether hub.toml or the repo's hagos.toml sets key
// for the loop.
func (l LoopConfig) SetElsewhere(key string) bool { return l.under != nil && l.under.set[key] }

// TemplateErr returns any error encountered reading the prompt file's front matter.
func (l LoopConfig) TemplateErr() string { return l.tmplErr }

// IsHome reports whether a home config (hub.toml or config.toml) defines this loop.
func (l LoopConfig) IsHome() bool { return l.home }

// IsOwn reports whether this machine's own config.toml defines this loop.
func (l LoopConfig) IsOwn() bool { return l.own }

// SetOwn marks this loop as defined in this machine's own config (for tests).
func (l *LoopConfig) SetOwn(own bool) {
	l.own = own
	if own {
		l.home = true
	}
}

// SetHome marks this loop as defined in a home config (for tests).
func (l *LoopConfig) SetHome(home bool) { l.home = home }

// Problem says why a loop that is on cannot run, or "".
func (l LoopConfig) Problem() string {
	switch {
	case len(l.skipped) > 0:
		return fmt.Sprintf("%s has keys for it that this Hagos does not know (%s); update Hagos here: hagos machine sync, on the hub",
			HubConfigFile, ShowKeys(l.skipped))
	case l.tmplErr != "":
		return l.tmplErr
	case l.Prompt == "" && l.PromptFile == "":
		return "no prompt"
	case l.Every == "" && len(l.At) == 0:
		return "no every or at"
	case len(l.Days) > 0 && len(l.At) == 0:
		return "days needs at"
	}
	return ""
}

// IsOn reports whether the loop is enabled on this machine's config layers.
func (l LoopConfig) IsOn() bool { return l.home && (l.On == nil || *l.On) }

// ShipMode is the effective ship setting ("true", "draft", or "false").
func (l LoopConfig) ShipMode() string { return FirstNonEmpty(l.Ship, "true") }

// FreeAtMode is the effective free_at setting ("idle", "pr", or "gone").
func (l LoopConfig) FreeAtMode() string { return l.FreeAtFor(l.ShipMode()) }

// FreeAtFor is FreeAtMode for runs that ship like ship (true, draft or
// false), which the repo's autonomy may have cut down.
func (l LoopConfig) FreeAtFor(ship string) string {
	if l.FreeAt != "" {
		return l.FreeAt
	}
	if ship == "false" {
		return "idle"
	}
	return "pr"
}

// MaxOpenCount is the effective max_open limit.
func (l LoopConfig) MaxOpenCount() int {
	if l.MaxOpen > 0 {
		return l.MaxOpen
	}
	return 1
}

// MaxWaitingCount is the effective max_waiting limit.
func (l LoopConfig) MaxWaitingCount() int {
	if l.MaxWaiting > 0 {
		return l.MaxWaiting
	}
	return 3
}

// Schedule formats the loop's schedule for display.
func (l LoopConfig) Schedule() string {
	if l.Every != "" {
		return "every " + l.Every
	}
	if len(l.At) > 0 && len(l.Days) > 0 {
		return "at " + strings.Join(l.At, ", ") + " on " + strings.Join(l.Days, ", ")
	}
	if len(l.At) > 0 {
		return "at " + strings.Join(l.At, ", ")
	}
	return "-"
}

// Next is when the loop is due after from. With backoff, each run in a row
// that found nothing doubles the wait, up to 8 times. An at loop skips times,
// so it stays on them.
func (l LoopConfig) Next(from time.Time, nothing int) time.Time {
	steps := 1
	if l.Backoff {
		steps = 1 << min(nothing, 3)
	}
	if l.Every != "" {
		d, _ := time.ParseDuration(l.Every)
		return from.Add(d * time.Duration(steps))
	}
	for range steps {
		from = l.NextAt(from)
	}
	return from
}

// NextAt is the first of the at times after from, on a day the loop runs.
func (l LoopConfig) NextAt(from time.Time) time.Time {
	var best time.Time
	for _, at := range l.At {
		t, err := time.Parse("15:04", at)
		if err != nil {
			continue
		}
		for day := 0; day <= 7; day++ { // 7: the same day next week, when today's time has passed
			c := time.Date(from.Year(), from.Month(), from.Day()+day, t.Hour(), t.Minute(), 0, 0, from.Location())
			if len(l.Days) > 0 && !slices.Contains(l.Days, LoopWeekdays[c.Weekday()]) {
				continue
			}
			if c.After(from) && (best.IsZero() || c.Before(best)) {
				best = c
			}
		}
	}
	return best
}
