package loop

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"
	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/harness"
)

// The phone's loop editor changes the settings of a repo's loop, in your
// home config, and of a template, in ~/.config/hagos/loops.

// Editable are the keys of a loop the editor changes, in the order new
// ones are written.
var Editable = []string{"every", "at", "days", "prompt", "harness", "model", "effort", "machine", "ship", "free_at", "max_open", "max_waiting", "backoff", "check"}

// Values are new settings of a loop by key, as JSON values: "2h",
// ["09:00"], 3, true. null, "" and [] take the key out.
type Values map[string]json.RawMessage

// literals are the values as TOML, in the order of Editable. "" takes the
// key out.
func (v Values) literals() ([][2]string, error) {
	for _, k := range config.SortedKeys(v) {
		if !slices.Contains(Editable, k) {
			return nil, fmt.Errorf("%s is not a setting the loop editor changes", k)
		}
	}
	var out [][2]string
	for _, k := range Editable {
		raw, ok := v[k]
		if !ok {
			continue
		}
		lit, err := literal(k, raw)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", k, err)
		}
		out = append(out, [2]string{k, lit})
	}
	return out, nil
}

// literal is one value as TOML.
func literal(key string, raw json.RawMessage) (string, error) {
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return "", nil
	}
	switch key {
	case "at", "days":
		var list []string
		if err := json.Unmarshal(raw, &list); err != nil {
			return "", errors.New("not a list of text")
		}
		var quoted []string
		for _, s := range list {
			if s = strings.TrimSpace(s); s != "" {
				quoted = append(quoted, config.TOMLString(s))
			}
		}
		if len(quoted) == 0 {
			return "", nil
		}
		return "[" + strings.Join(quoted, ", ") + "]", nil
	case "max_open", "max_waiting":
		var n int
		if err := json.Unmarshal(raw, &n); err != nil {
			return "", errors.New("not a whole number")
		}
		return strconv.Itoa(n), nil
	case "backoff":
		var b bool
		if err := json.Unmarshal(raw, &b); err != nil {
			return "", errors.New("not true or false")
		}
		return strconv.FormatBool(b), nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		var b bool
		if key != "ship" || json.Unmarshal(raw, &b) != nil {
			return "", errors.New("not text")
		}
		s = strconv.FormatBool(b)
	}
	switch s = strings.TrimSpace(s); {
	case s == "":
		return "", nil
	case key == "ship" && (s == "true" || s == "false"):
		return s, nil
	}
	return config.TOMLString(s), nil
}

// schedule makes the schedule in set one whole: every, or at with days.
// The keys it does not use are taken out of your table. In a repo's loop
// (repo), one of them is set empty instead when a key you leave out would
// still bring it in: from hub.toml or the repo's hagos.toml, and for days
// also from the template. With all three empty, a repo's loop runs as
// the template or hagos.toml says again.
func schedule(set [][2]string, l config.LoopConfig, repo bool) ([][2]string, error) {
	value := map[string]string{}
	for _, kv := range set {
		value[kv[0]] = kv[1]
	}
	_, e := value["every"]
	_, a := value["at"]
	_, d := value["days"]
	if !e && !a && !d {
		return set, nil
	}
	every, at, days := value["every"], value["at"], value["days"]
	switch {
	case every != "" && at != "":
		return nil, errors.New("use every or at, not both")
	case days != "" && at == "":
		return nil, errors.New("days needs at")
	}
	inh := l.Inherited()
	empty := func(brings bool, v string) string {
		if repo && brings {
			return v
		}
		return ""
	}
	switch {
	case every != "":
		at = empty(l.SetElsewhere("at") && len(inh.At) > 0, "[]")
		days = empty(l.SetElsewhere("days") && len(inh.Days) > 0, "[]")
	case at != "":
		every = empty(l.SetElsewhere("every") && inh.Every != "", `""`)
		if days == "" {
			days = empty(len(inh.Days) > 0, "[]")
		}
	}
	out := slices.DeleteFunc(slices.Clone(set), func(kv [2]string) bool {
		return kv[0] == "every" || kv[0] == "at" || kv[0] == "days"
	})
	return append([][2]string{{"every", every}, {"at", at}, {"days", days}}, out...), nil
}

// agent makes a harness of your own replace the model and effort the loop
// gets from elsewhere, as a harness for one run does (Def.WithAgent).
// When set picks your harness, a model or effort you leave out is set
// empty when hub.toml, hagos.toml or the template has one; when it picks
// the harness the loop gets anyway, those empty keys go again. A model or
// effort you take out with your harness is set empty too. An edit that
// leaves harness, model and effort alone leaves them as they are. mine is
// your table as it is.
func agent(set [][2]string, l config.LoopConfig, mine map[string]any, repoHarness string) [][2]string {
	value := map[string]string{}
	for _, kv := range set {
		value[kv[0]] = kv[1]
	}
	own, _ := mine["harness"].(string)
	lit, picked := value["harness"]
	if picked {
		own = unquote(lit)
	}
	inh := l.Inherited()
	differs := own != "" && harness.Name(own) != harness.Name(config.FirstNonEmpty(inh.Harness, repoHarness))

	for _, kf := range [][2]string{{"model", inh.Model}, {"effort", inh.Effort}} {
		k, from := kf[0], kf[1]
		lit, inSet := value[k]
		cur, inMine := mine[k]
		switch {
		case differs && from != "" && (inSet && lit == "" || picked && !inSet && !inMine):
			set = put(set, k, `""`)
		case !differs && picked && !inSet && inMine && cur == "":
			set = put(set, k, "")
		}
	}
	return set
}

// put sets key in set to v.
func put(set [][2]string, key, v string) [][2]string {
	for i, kv := range set {
		if kv[0] == key {
			set[i][1] = v
			return set
		}
	}
	return append(set, [2]string{key, v})
}

// unquote is the text of a TOML string literal.
func unquote(lit string) string {
	var v struct{ V string }
	_, _ = toml.Decode("V = "+lit, &v)
	return v.V
}

// checkValues says why the values in set cannot work, before they are
// written: they are checked as a template's settings.
func checkValues(set [][2]string) error {
	var lines []string
	for _, kv := range set {
		if kv[1] != "" && kv[0] != "prompt" {
			lines = append(lines, kv[0]+" = "+kv[1])
		}
	}
	_, err := config.ParseLoopTemplate(strings.Join(lines, "\n"))
	return err
}

// homeFile is the home config of a repo, as loop add and the editor
// change it: the repo's own file, or config.toml, as text with
// [repos.<name>] tables.
type homeFile struct {
	repo string
	path string
	own  bool
	old  []byte // as it was; nil: there was no file
	bak  []byte // its .bak as it was; nil: there was none
	text string
}

func readHome(repo string) (*homeFile, error) {
	h := &homeFile{repo: repo}
	h.path, h.own = config.HomeRepoFile(repo)
	data, err := os.ReadFile(h.path)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	h.old, h.text = data, string(data)
	if h.bak, err = os.ReadFile(h.path + ".bak"); err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	if h.own { // edit it as the [repos.<name>] it stands for
		h.text = config.FromLocal(h.text, repo)
	}
	return h, nil
}

// write writes the text back.
func (h *homeFile) write() error {
	text := h.text
	if h.own {
		text = config.ToLocal(text, h.repo)
		// ToLocal heads it with a comment; keep the file as it was.
		if head := "# hagos config for " + h.repo + "\n"; !bytes.HasPrefix(h.old, []byte(head)) {
			text = strings.TrimLeft(strings.TrimPrefix(text, head), "\n")
		}
	}
	if err := os.MkdirAll(filepath.Dir(h.path), 0o755); err != nil {
		return err
	}
	return config.WriteTOML(h.path, text)
}

// undo puts the file back as it was before write, and its .bak, which
// write replaced with the old file.
func (h *homeFile) undo() error {
	var err, bakErr error
	if h.old == nil {
		err = os.Remove(h.path)
	} else {
		err = os.WriteFile(h.path, h.old, 0o644)
	}
	switch {
	case h.bak != nil:
		bakErr = os.WriteFile(h.path+".bak", h.bak, 0o644)
	case len(h.old) > 0:
		bakErr = os.Remove(h.path + ".bak")
	}
	return errors.Join(err, bakErr)
}

// table is the keys of loop name in the file: your table, or nil.
func (h *homeFile) table(name string) (map[string]any, error) {
	var raw struct {
		Repos map[string]struct {
			Loops map[string]map[string]any `toml:"loops"`
		} `toml:"repos"`
	}
	if _, err := toml.Decode(h.text, &raw); err != nil {
		return nil, fmt.Errorf("%s: %w", config.Tilde(h.path), err)
	}
	return raw.Repos[h.repo].Loops[name], nil
}

// loopTable is the [repos.<repo>.loops.<name>] table of loop name, and the
// table a new one goes after.
func loopTable(repo, name string) (tbl, parent string) {
	parent = "repos." + config.TOMLKey(repo)
	return parent + ".loops." + config.TOMLKey(name), parent
}

// Edit changes the settings of loop name of r in your home config: the
// [repos.<repo>.loops.<name>] table loop add writes. A key you take out
// comes from the template, or the repo's hagos.toml, again. When the
// config does not load after, the file goes back as it was. It says what
// it did.
func Edit(r *git.Repo, name string, values Values) (string, error) {
	set, err := values.literals()
	if err != nil {
		return "", err
	}
	if len(set) == 0 {
		return "Nothing to change", nil
	}
	unlock, err := config.LockHome()
	if err != nil {
		return "", err
	}
	defer unlock()
	cfg, err := config.Load(r)
	if err != nil {
		return "", err
	}
	key := r.Name + "/" + name
	l, ok := cfg.Loops[name]
	if !ok {
		return "", fmt.Errorf("%s has no loop called %s", r.Name, name)
	}
	if why := readOnly(key, l); why != "" {
		return "", errors.New(why)
	}
	h, err := readHome(r.Name)
	if err != nil {
		return "", err
	}
	mine, err := h.table(name)
	if err != nil {
		return "", err
	}

	if set, err = schedule(set, l, true); err != nil {
		return "", err
	}
	set = agent(set, l, mine, cfg.Harness)
	if err := checkValues(set); err != nil {
		return "", err
	}
	for _, kv := range set {
		if kv[0] == "prompt" && kv[1] != "" && l.PromptFile != "" {
			return "", fmt.Errorf("%s reads its prompt from %s: change it there", key, config.Tilde(l.PromptPath()))
		}
	}
	if !l.IsHome() {
		// A table in your config turns a loop of hagos.toml on.
		set = append([][2]string{{"on", "false"}}, set...)
	}

	tbl, parent := loopTable(r.Name, name)
	h.text = config.SetTableKeys(h.text, tbl, parent, set)
	if err := h.write(); err != nil {
		return "", err
	}
	d, err := loaded(r, name)
	if err != nil {
		if uerr := h.undo(); uerr != nil {
			return "", fmt.Errorf("%w; putting %s back failed too: %v", err, config.Tilde(h.path), uerr)
		}
		return "", fmt.Errorf("nothing changed: %w", err)
	}

	msg := fmt.Sprintf("Saved %s in %s: %s", key, config.Tilde(h.path), d.Loop.Schedule())
	switch m, here, _ := d.Machine(); {
	case !d.Loop.IsOn():
		msg += "\nIt is off: turn it on to run it"
	case d.Problem() != "":
		msg += "\nIt cannot run yet: " + d.Problem()
	case !here && m != "":
		msg += fmt.Sprintf("\nIt runs on %s: hagos machine sync sends it there", m)
	}
	return msg, nil
}

// readOnly says why the editor cannot change loop l on this machine, or
// "". A loop only hub.toml has runs where the hub says: a table here would
// make it run on this machine too.
func readOnly(key string, l config.LoopConfig) string {
	if l.IsHome() && !l.IsOwn() {
		return fmt.Sprintf("%s comes from %s, which hagos machine sync writes: change it on the Mac that syncs", key, config.HubConfigFile)
	}
	return ""
}

// loaded is loop name of r as the config has it now, with a harness,
// model and effort that go together.
func loaded(r *git.Repo, name string) (Def, error) {
	cfg, err := config.Load(r)
	if err != nil {
		return Def{}, err
	}
	l, ok := cfg.Loops[name]
	if !ok {
		return Def{}, fmt.Errorf("%s has no loop called %s after the change", r.Name, name)
	}
	d := Def{Repo: r, Cfg: cfg, Name: name, Loop: l}
	return d, d.CheckAgent()
}

// Settings are a loop's settings as the editor shows them.
type Settings struct {
	File           string         `json:"file"`                      // where they are saved
	Mine           map[string]any `json:"mine"`                      // the keys there
	Inherited      map[string]any `json:"inherited,omitempty"`       // a repo's loop: what it has for a key left out
	On             bool           `json:"on"`                        // a repo's loop: on
	Template       string         `json:"template,omitempty"`        // the template it reads its prompt from
	PromptFile     string         `json:"prompt_file,omitempty"`     // the file it reads its prompt from
	RepoHarness    string         `json:"repo_harness,omitempty"`    // the harness without one of its own
	DefaultMachine string         `json:"default_machine,omitempty"` // the machine without one of its own
	Prompt         string         `json:"prompt,omitempty"`          // a template's prompt
	UsedBy         []string       `json:"used_by,omitempty"`         // the loops that use a template
	ReadOnly       string         `json:"read_only,omitempty"`       // why the editor cannot change it here
}

// SettingsOf is what the editor shows for loop d: the keys of your table
// and what the loop has without them.
func SettingsOf(d Def) (Settings, error) {
	h, err := readHome(d.Repo.Name)
	if err != nil {
		return Settings{}, err
	}
	mine, err := h.table(d.Name)
	if err != nil {
		return Settings{}, err
	}
	s := Settings{
		File:           config.Tilde(h.path),
		Mine:           shown(mine),
		Inherited:      inherited(d.Loop.Inherited()),
		On:             d.Loop.IsOn(),
		RepoHarness:    d.Cfg.Harness,
		DefaultMachine: d.Cfg.DefaultMachine,
		ReadOnly:       readOnly(d.Key(), d.Loop),
	}
	if d.Loop.PromptFile != "" {
		s.PromptFile = config.Tilde(d.Loop.PromptPath())
		s.Template = templateOf(d.Loop)
	}
	return s, nil
}

// shown is a table's keys as JSON values: ship is always text.
func shown(t map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range t {
		if b, ok := v.(bool); ok && k == "ship" {
			v = strconv.FormatBool(b)
		}
		out[k] = v
	}
	return out
}

// inherited is the editable keys l has a value for.
func inherited(l config.LoopConfig) map[string]any {
	out := map[string]any{}
	v := reflect.ValueOf(l)
	for i := 0; i < v.NumField(); i++ {
		key, _, _ := strings.Cut(v.Type().Field(i).Tag.Get("toml"), ",")
		if slices.Contains(Editable, key) && !v.Field(i).IsZero() {
			out[key] = v.Field(i).Interface()
		}
	}
	return out
}

// templateOf is the template l reads its prompt from, or "".
func templateOf(l config.LoopConfig) string {
	path := l.PromptPath()
	name, ok := strings.CutSuffix(filepath.Base(path), ".md")
	if !ok || CheckName(name) != nil || !config.SamePath(filepath.Dir(path), filepath.Dir(TemplatePath(name))) {
		return ""
	}
	return name
}

// TemplateUsers are the keys of the loops in defs that read template
// name.
func TemplateUsers(name string, defs []Def) []string {
	users := []string{}
	for _, d := range defs {
		if usesTemplate(d, name) {
			users = append(users, d.Key())
		}
	}
	return users
}

func usesTemplate(d Def, name string) bool {
	return d.Loop.PromptFile != "" && config.SamePath(d.Loop.PromptPath(), TemplatePath(name))
}

// problems are why the loops that use template name cannot run, and the
// configs that do not load, as "<loop>: <why>" lines.
func problems(name string, defs func() ([]Def, []error)) []string {
	all, errs := defs()
	var out []string
	for _, err := range errs {
		out = append(out, err.Error())
	}
	for _, d := range all {
		if !usesTemplate(d, name) {
			continue
		}
		p := d.Problem()
		if err := d.CheckAgent(); err != nil && p == "" {
			p = err.Error()
		}
		if p != "" {
			out = append(out, d.Key()+": "+p)
		}
	}
	return out
}

// TemplateSettings is what the editor shows for template name: its
// settings, its prompt and the loops in defs that use it.
func TemplateSettings(name string, defs []Def) (Settings, error) {
	if err := CheckName(name); err != nil {
		return Settings{}, err
	}
	data, err := os.ReadFile(TemplatePath(name))
	if err != nil {
		return Settings{}, err
	}
	front, prompt := config.SplitFrontMatter(string(data))
	mine := map[string]any{}
	if _, err := toml.Decode(front, &mine); err != nil {
		return Settings{}, fmt.Errorf("%s: %w", config.Tilde(TemplatePath(name)), err)
	}
	return Settings{
		File:     config.Tilde(TemplatePath(name)),
		Mine:     shown(mine),
		Template: name,
		Prompt:   strings.TrimSpace(prompt),
		UsedBy:   TemplateUsers(name, defs),
	}, nil
}

// EditTemplate changes the settings of template name, and its prompt
// when values has one. A key you take out goes back to the default. The
// file must still be a template that works (CheckTemplate), and the loops
// in defs that use it must not get a new problem: else the file goes back
// as it was. defs runs inside the lock. It says what it did.
func EditTemplate(name string, values Values, defs func() ([]Def, []error)) (string, error) {
	if err := CheckName(name); err != nil {
		return "", err
	}
	values = maps.Clone(values)
	var prompt *string
	if raw, ok := values["prompt"]; ok {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return "", errors.New("prompt: not text")
		}
		if s = strings.TrimSpace(s); s == "" {
			return "", errors.New("the prompt cannot be empty")
		}
		prompt = &s
		delete(values, "prompt")
	}
	set, err := values.literals()
	if err != nil {
		return "", err
	}
	if set, err = schedule(set, config.LoopConfig{}, false); err != nil {
		return "", err
	}
	if err := checkValues(set); err != nil {
		return "", err
	}

	unlock, err := config.LockHome()
	if err != nil {
		return "", err
	}
	defer unlock()
	path := TemplatePath(name)
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	front, body := config.SplitFrontMatter(string(data))
	if prompt != nil {
		body = *prompt + "\n"
	}
	front = strings.TrimRight(config.SetKeys(strings.TrimRight(front, "\n"), set), "\n")
	if front != "" {
		front += "\n"
	}
	text := config.FrontMatter + "\n" + front + config.FrontMatter + "\n" + body
	if err := CheckTemplate(text); err != nil {
		return "", fmt.Errorf("not saved: %w", err)
	}

	before := problems(name, defs)
	if err := config.WriteFileAtomic(path, []byte(text), 0o644); err != nil {
		return "", err
	}
	for _, p := range problems(name, defs) {
		if slices.Contains(before, p) {
			continue
		}
		if err := config.WriteFileAtomic(path, data, 0o644); err != nil {
			return "", fmt.Errorf("%s; putting %s back failed too: %v", p, config.Tilde(path), err)
		}
		return "", fmt.Errorf("not saved, a loop that uses it would break: %s", p)
	}

	l := config.LoopConfig{PromptFile: path}
	l.ApplyTemplate()
	return fmt.Sprintf("Saved %s: %s", config.Tilde(path), l.Schedule()), nil
}

// RemoveTemplate deletes template name, unless a loop reads it: its runs
// would have no prompt. defs lists the loops; it runs after the lock, so a
// loop added just before counts.
func RemoveTemplate(name string, defs func() ([]Def, []error)) (string, error) {
	if err := CheckName(name); err != nil {
		return "", err
	}
	unlock, err := config.LockHome()
	if err != nil {
		return "", err
	}
	defer unlock()
	all, errs := defs()
	if len(errs) > 0 {
		return "", fmt.Errorf("cannot tell if a loop uses template %s, so it stays: %w", name, errors.Join(errs...))
	}
	if users := TemplateUsers(name, all); len(users) > 0 {
		return "", fmt.Errorf("%s uses template %s: remove that loop first", strings.Join(users, ", "), name)
	}
	path := TemplatePath(name)
	if err := os.Remove(path); err != nil {
		if os.IsNotExist(err) {
			return "", fmt.Errorf("there is no template %s", name)
		}
		return "", err
	}
	return "Removed " + config.Tilde(path), nil
}
