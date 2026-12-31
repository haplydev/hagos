package phone

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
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

// Only these settings go through the hub and repo form. Plugin settings
// have their own allowlist. The same file holds credentials and commands.
func configDefaults() map[string]string {
	c := config.Default()
	return map[string]string{
		"default_repo":       c.DefaultRepo,
		"harness":            c.Harness,
		"review_harness":     c.ReviewHarness,
		"plan_gate":          c.PlanGateLevel(),
		"autonomy":           c.AutonomyLevel(),
		"auto_ship":          config.FirstNonEmpty(c.AutoShip, "false"),
		"auto_review":        strconv.FormatBool(c.AutoReview),
		"auto_review_rounds": strconv.Itoa(c.AutoRounds),
		"self_review":        strconv.FormatBool(c.SelfReview),
		"pr_description":     c.PRDescription,
		"auto_pr_feedback":   strconv.FormatBool(c.AutoPRFeedback),
		"auto_fix_checks":    strconv.FormatBool(c.AutoFixChecks),
		"auto_fix_main":      strconv.FormatBool(c.AutoFixMain),
		"auto_merge":         strconv.FormatBool(c.AutoMerge),
		"pull_on_merge":      strconv.FormatBool(c.PullOnMerge),
		"auto_gc":            strconv.FormatBool(c.AutoGC),
		"max_children":       strconv.Itoa(c.MaxChildren),
	}
}

// The app edits one layer. Inherited is what removing a key restores,
// before the checkout's own file (Local), which the app never writes.
type configSettings struct {
	File      string            `json:"file"`
	Table     string            `json:"table,omitempty"`
	Mine      map[string]string `json:"mine"`
	Inherited map[string]string `json:"inherited"`
	Local     map[string]string `json:"local,omitempty"`
	LocalFile string            `json:"localFile,omitempty"`
	Version   string            `json:"version"`
}

type configEdit struct {
	configSettings
	cfg    config.Config // current settings for resolving the hub's repos
	path   string
	text   string
	raw    map[string]any // the entire file
	target map[string]any // the table being edited, within raw
}

func configText(path string) (string, map[string]any, error) {
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return "", nil, err
	}
	raw := map[string]any{}
	if _, err := toml.Decode(string(data), &raw); err != nil {
		return "", nil, fmt.Errorf("check the TOML in %s on the hub", filepath.Base(path))
	}
	return string(data), raw, nil
}

func repoTable(raw map[string]any, name string) map[string]any {
	repos, _ := raw["repos"].(map[string]any)
	table, _ := repos[name].(map[string]any)
	return table
}

func readConfigEdit(repo *git.Repo) (*configEdit, error) {
	// Check the layers with the same loader as a start. A parse error
	// can quote private parts of the file, so keep it on the hub.
	cfg, err := config.Load(repo)
	if err != nil {
		where := "on the hub"
		if repo.Name != "" {
			where = "in this repo on the hub"
		}
		return nil, fmt.Errorf("the config does not load. Run hagos config %s to see why", where)
	}

	e := &configEdit{cfg: cfg}
	e.Inherited = configDefaults()
	if repo.Name != "" {
		delete(e.Inherited, "default_repo")
	}
	copyKeys := func(dst map[string]string, raw map[string]any) {
		for key := range e.Inherited {
			if v, ok := raw[key]; ok {
				value := fmt.Sprint(v)
				if key == "harness" || key == "review_harness" {
					value = harness.Name(value)
				}
				dst[key] = value
			}
		}
	}

	_, hub, err := configText(filepath.Join(config.ConfigHome(), config.HubConfigFile))
	if err != nil {
		return nil, err
	}
	copyKeys(e.Inherited, hub)

	e.path = filepath.Join(config.ConfigHome(), "config.toml")
	e.text, e.raw, err = configText(e.path)
	if err != nil {
		return nil, err
	}
	e.target = e.raw
	if repo.Name != "" {
		copyKeys(e.Inherited, repoTable(hub, repo.Name))
		copyKeys(e.Inherited, e.raw)
		if err := e.selectRepo(repo.Name); err != nil {
			return nil, err
		}

		if files := config.RepoConfigFiles(repo.Primary); len(files) > 0 {
			_, local, err := configText(files[0])
			if err != nil {
				return nil, err
			}
			e.LocalFile = filepath.Base(files[0])
			e.Local = map[string]string{}
			copyKeys(e.Local, local)
		}
	}
	e.File, _ = filepath.Rel(config.ConfigHome(), e.path)
	e.Mine = map[string]string{}
	copyKeys(e.Mine, e.target)

	// Bind the revision to the selected checkout as well as the visible
	// values. An unrelated edit (say, a new loop) can stay in place.
	data, err := json.Marshal(e.configSettings)
	if err != nil {
		return nil, err
	}
	e.Version = fmt.Sprintf("%x", sha256.Sum256(append(data, repo.Primary...)))
	return e, nil
}

// A dotted key or a subtable alone puts a repo in config.toml. Only ask
// HomeRepoFile where new settings go when that file has nothing for it.
func (e *configEdit) selectRepo(name string) error {
	e.Table = "repos." + config.TOMLKey(name)
	if table := repoTable(e.raw, name); table != nil {
		e.target = table
		return nil
	}

	if path, own := config.HomeRepoFile(name); own {
		text, raw, err := configText(path)
		if err != nil {
			return err
		}
		e.path, e.text, e.Table = path, text, ""
		e.raw, e.target = raw, raw
		return nil
	}

	tables, _ := e.raw["repos"].(map[string]any)
	if tables == nil {
		tables = map[string]any{}
		e.raw["repos"] = tables
	}
	e.target = map[string]any{}
	tables[name] = e.target
	return nil
}

// configValue accepts a single choice from the form.
// Values are quoted here, never supplied by the browser as TOML.
func configValue(key, value string, repos []string) (any, error) {
	switch key {
	case "auto_review_rounds", "max_children":
		if n, err := strconv.ParseUint(value, 10, 31); err == nil {
			return int64(n), nil
		}
	case "harness", "review_harness":
		if slices.Contains(harness.Names(), value) || key == "review_harness" && value == "" {
			return value, nil
		}
	case "default_repo":
		matches := 0
		for _, name := range repos {
			if filepath.Base(name) == value {
				matches++
			}
		}
		if matches == 1 && !strings.ContainsAny(value, "\r\n") {
			return value, nil
		}
		return nil, errors.New("pick a default repo with a unique name on this hub")
	case "autonomy":
		if slices.Contains(config.AutonomyLevels, value) {
			return value, nil
		}
	case "plan_gate":
		if slices.Contains(config.PlanGateLevels, value) {
			return value, nil
		}
	case "pr_description":
		if value == "agent" || value == "commits" {
			return value, nil
		}
	default:
		if key == "auto_ship" && value == "draft" {
			return value, nil
		}
		if value == "true" || value == "false" {
			return value == "true", nil
		}
	}
	return nil, fmt.Errorf("invalid value for %s", key)
}

func (e *configEdit) save(changes map[string]*string, repos []string) error {
	var set [][2]string
	for _, key := range config.SortedKeys(changes) {
		if _, ok := e.Inherited[key]; !ok {
			return fmt.Errorf("the config editor cannot change %q here", key)
		}
		value := changes[key]
		if value == nil {
			if _, ok := e.target[key]; !ok {
				continue
			}
			delete(e.target, key)
			set = append(set, [2]string{key, ""})
			continue
		}
		v, err := configValue(key, *value, repos)
		if err != nil {
			return err
		}
		e.target[key] = v
		lit := fmt.Sprint(v)
		if s, ok := v.(string); ok {
			lit = config.TOMLString(s)
		}
		set = append(set, [2]string{key, lit})
	}

	if len(set) == 0 {
		return nil
	}

	var text string
	if e.Table == "" {
		text = config.SetKeys(e.text, set)
	} else {
		text = config.SetTableKeys(e.text, e.Table, "repos", set)
	}
	return e.write(text)
}

// A spelling SetKeys cannot edit (e.g. a dotted key instead of a table)
// must never silently change another table, leave the old value in place
// or drop unrelated data. Compare the whole result before writing.
func (e *configEdit) write(text string) error {
	check := map[string]any{}
	if _, err := toml.Decode(text, &check); err != nil || !reflect.DeepEqual(check, e.raw) {
		return fmt.Errorf("could not safely edit %s. Edit it on the hub instead", e.File)
	}

	perm := os.FileMode(0o600)
	if st, err := os.Lstat(e.path); err == nil {
		if !st.Mode().IsRegular() || st.Mode().Perm()&0o200 == 0 {
			return fmt.Errorf("%s is not a writable regular file. Edit it on the hub instead", e.File)
		}
		perm = st.Mode().Perm()
	} else if !os.IsNotExist(err) {
		return err
	}

	// An editor outside Hagos does not take LockHome.
	data, err := os.ReadFile(e.path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if string(data) != e.text {
		return errConfigChanged
	}
	return config.WriteFileAtomic(e.path, []byte(text), perm)
}

// These defaults are also used by the running phone server, between
// requests. Publish the two together after a successful global save.
type startDefaults struct {
	harness string
	repo    string
}

var errConfigChanged = errors.New("The settings changed on the hub. Reload them before saving.")

type configUpdate struct {
	Version string             `json:"version"`
	Changes map[string]*string `json:"changes"`
}

func readConfigUpdate(w http.ResponseWriter, r *http.Request) (configUpdate, bool) {
	var body configUpdate
	if r.Method == http.MethodPost {
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
		dec.DisallowUnknownFields()
		if dec.Decode(&body) != nil || dec.Decode(new(any)) != io.EOF || body.Version == "" || len(body.Changes) == 0 {
			http.Error(w, "send the config version and changes as JSON", http.StatusBadRequest)
			return body, false
		}
	}
	return body, true
}

func (rm *Server) handleConfig(w http.ResponseWriter, r *http.Request) {
	body, ok := readConfigUpdate(w, r)
	if !ok {
		return
	}

	repo := &git.Repo{}
	if name := r.URL.Query().Get("repo"); name != "" {
		path, ok := rm.repoPath(name)
		if !ok {
			http.Error(w, "pick a repo on this hub", http.StatusBadRequest)
			return
		}
		repo.Primary, repo.Name = path, filepath.Base(path)
	}

	e, err := rm.editConfig(repo, body)
	switch {
	case errors.Is(err, errConfigChanged):
		http.Error(w, err.Error(), http.StatusConflict)
	case err != nil:
		http.Error(w, err.Error(), http.StatusBadRequest)
	case r.Method == http.MethodPost:
		writeJSON(w, map[string]string{"message": "Saved " + e.File})
	default:
		writeJSON(w, e.configSettings)
	}
}

// A read and any changes to it run under one lock. Publish new defaults
// before releasing it, so an older save cannot overwrite a newer one.
func (rm *Server) editConfig(repo *git.Repo, body configUpdate) (*configEdit, error) {
	var repos []string
	if body.Changes["default_repo"] != nil {
		repos = rm.repoNames()
	}
	unlock, err := config.LockHome()
	if err != nil {
		return nil, err
	}
	defer unlock()

	e, err := readConfigEdit(repo)
	if err != nil || body.Changes == nil {
		return e, err
	}
	if body.Version != e.Version {
		return nil, errConfigChanged
	}
	if err := e.save(body.Changes, repos); err != nil {
		return nil, err
	}

	if repo.Name == "" {
		value := func(key string) string {
			if v, ok := e.raw[key].(string); ok {
				return v
			}
			return e.Inherited[key]
		}
		rm.defaults.Store(&startDefaults{harness.Name(value("harness")), value("default_repo")})
	}
	rm.agentList.changed()
	rm.loopList.changed()
	return e, nil
}
