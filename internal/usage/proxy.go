package usage

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hanse/agentctl/internal/config"
	"github.com/hanse/agentctl/internal/harness"
)

// The usage proxy: Claude Code sends its API requests to 127.0.0.1:8401
// (ANTHROPIC_BASE_URL in ~/.claude/settings.json), and the proxy passes
// them on to api.anthropic.com unchanged, streams included. Every reply
// carries the plan limits as headers (anthropic-ratelimit-unified-5h-
// utilization and so on), which the proxy saves for `agentctl usage`.
//
// It sees the sign-in token on each request, as it must to pass it on, but
// never stores or logs it, and listens on 127.0.0.1 only. When it is down,
// Claude Code cannot reach the API, so launchd keeps it running and
// `agentctl doctor` checks it.

const (
	ProxyPort    = 8401
	ProxyLabel   = "dev.agentctl.usage"
	HealthPath   = "/.agentctl/health"
	anthropicAPI = "https://api.anthropic.com"
)

// LaunchAgent manages macOS launchd user agents for the usage proxy.
type LaunchAgent interface {
	Install(plist, label string, args []string, env map[string]string, logPath string, throttle int, restart bool) error
	Bootout(label string)
}

// DoctorReporter receives health-check findings for `agentctl doctor`.
type DoctorReporter interface {
	Section(title string)
	OK(msg string)
	Warn(msg, fix string)
	Fail(msg, fix string)
}

// ProxyURL returns the local URL of the usage proxy.
func ProxyURL() string { return "http://127.0.0.1:" + strconv.Itoa(ProxyPort) }

func claudeLimitsPath() string { return filepath.Join(config.StateDir(), "claude-limits.json") }

// LoadClaudeLimits loads saved Claude plan limits captured by the usage proxy.
func LoadClaudeLimits() (PlanLimits, error) {
	var l PlanLimits
	data, err := os.ReadFile(claudeLimitsPath())
	if err == nil {
		err = json.Unmarshal(data, &l)
	}
	return l, err
}

// LimitsFromHeaders reads the plan limits from an Anthropic reply. ok is
// false when the reply has none (API keys get other rate limit headers).
func LimitsFromHeaders(h http.Header, now time.Time) (PlanLimits, bool) {
	l := PlanLimits{Tool: ToolClaude, Seen: now}
	windows := map[string]*PlanWindow{}
	window := func(name string) *PlanWindow {
		if windows[name] == nil {
			windows[name] = &PlanWindow{Name: name, Used: -1}
		}
		return windows[name]
	}
	for k, v := range h {
		name, ok := strings.CutPrefix(strings.ToLower(k), "anthropic-ratelimit-unified-")
		if !ok || len(v) == 0 {
			continue
		}
		val := v[0]
		if name == "status" {
			l.Status = val
			continue
		}
		if strings.HasPrefix(name, "grace-") {
			continue
		}
		switch {
		case strings.HasSuffix(name, "-utilization"):
			if f, err := strconv.ParseFloat(val, 64); err == nil {
				window(strings.TrimSuffix(name, "-utilization")).Used = f * 100
			}
		case strings.HasSuffix(name, "-reset"):
			if n, err := strconv.ParseInt(val, 10, 64); err == nil {
				window(strings.TrimSuffix(name, "-reset")).ResetsAt = time.Unix(n, 0)
			}
		case strings.HasSuffix(name, "-status"):
			window(strings.TrimSuffix(name, "-status")).Status = val
		}
	}
	for _, w := range windows {
		if w.Used >= 0 { // a window has its utilization; overage-status alone is none
			l.Windows = append(l.Windows, *w)
		}
	}
	slices.SortFunc(l.Windows, func(a, b PlanWindow) int {
		if d := windowMinutes(a.Name) - windowMinutes(b.Name); d != 0 {
			return d
		}
		return strings.Compare(a.Name, b.Name)
	})
	return l, len(l.Windows) > 0
}

// NewProxy passes every request on to upstream and calls save with
// the plan limits of each reply that has them.
func NewProxy(upstream *url.URL, save func(PlanLimits)) http.Handler {
	rp := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(upstream) // also sets Host to the upstream's
		},
		FlushInterval: -1, // streamed replies (SSE) go on at once
		ModifyResponse: func(resp *http.Response) error {
			if l, ok := LimitsFromHeaders(resp.Header, time.Now()); ok {
				save(l)
			}
			return nil
		},
		ErrorLog: log.New(os.Stderr, "usage proxy: ", log.LstdFlags),
	}
	mux := http.NewServeMux()
	mux.HandleFunc(HealthPath, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintln(w, "agentctl usage proxy")
	})
	mux.Handle("/", rp)
	return mux
}

// RunProxy starts the local Claude usage proxy server and blocks until it exits.
func RunProxy() error {
	upstream, _ := url.Parse(anthropicAPI)
	var mu sync.Mutex
	save := func(l PlanLimits) {
		data, err := json.Marshal(l)
		if err != nil {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if err := config.WriteFileSafely(claudeLimitsPath(), data); err != nil {
			log.Printf("usage proxy: save limits: %v", err)
		}
	}
	srv := &http.Server{
		Addr:              "127.0.0.1:" + strconv.Itoa(ProxyPort),
		Handler:           NewProxy(upstream, save),
		ReadHeaderTimeout: 30 * time.Second,
	}
	log.Printf("usage proxy: %s -> %s", ProxyURL(), anthropicAPI)
	return srv.ListenAndServe()
}

// ProxyUp checks whether the local usage proxy responds on its health endpoint.
func ProxyUp() bool {
	c := http.Client{Timeout: 2 * time.Second}
	resp, err := c.Get(ProxyURL() + HealthPath)
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

// ProxyWarning says what is wrong when Claude Code is set to use the
// proxy but it does not answer.
func ProxyWarning() string {
	if base, _ := claudeSettingsEnv("ANTHROPIC_BASE_URL"); base != ProxyURL() || ProxyUp() {
		return ""
	}
	return "the usage proxy is not running, so Claude Code cannot reach the API: agentctl usage --install (or --uninstall to go direct)"
}

func usageProxyPlist() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, "Library", "LaunchAgents", ProxyLabel+".plist")
}

// usageOffPath marks that usage --uninstall turned tracking off, so make
// install does not turn it on again.
func usageOffPath() string { return filepath.Join(config.StateDir(), "usage-off") }

// Install sets up `agentctl usage` for every agent CLI on the PATH and
// says how each is counted. Claude Code gets the usage proxy and Antigravity
// gets its statusLine hook, for their plan limits. auto is make install's run,
// which leaves tracking off after usage --uninstall.
func Install(auto bool, la LaunchAgent) error {
	if _, err := os.Stat(usageOffPath()); err == nil {
		if auto {
			return nil
		}
		_ = os.Remove(usageOffPath())
	}
	var firstErr error
	fmt.Println("agentctl usage counts:")
	for _, h := range harness.All() {
		if !h.Installed() {
			continue
		}
		title, how := h.Name, "not counted: agentctl cannot read its usage yet"
		switch h.Kind {
		case "claude":
			title = ToolTitles[ToolClaude]
			var err error
			if how, err = installClaudeTracking(la); err != nil {
				how = "tokens and cost from its logs; no plan limits: " + err.Error()
				if firstErr == nil {
					firstErr = err
				}
			}
		case "codex":
			title, how = ToolTitles[ToolCodex], "tokens, cost and plan limits from its logs"
		case "pi":
			title, how = ToolTitles[ToolPi], "tokens and cost from its logs"
		case "agy":
			title = ToolTitles[ToolAntigravity]
			var err error
			if how, err = InstallAgyTracking(); err != nil {
				how = "tokens and cost from its logs; no plan limits: " + err.Error()
				if firstErr == nil {
					firstErr = err
				}
			}
		}
		fmt.Printf("  %-16s %s\n", title, how)
	}
	return firstErr
}

// installClaudeTracking starts the usage proxy and points Claude Code at it.
func installClaudeTracking(la LaunchAgent) (string, error) {
	const how = "tokens and cost from its logs, plan limits through the usage proxy"
	if runtime.GOOS != "darwin" {
		return "tokens and cost from its logs (the usage proxy for plan limits is macOS only for now)", nil
	}
	base, err := claudeSettingsEnv("ANTHROPIC_BASE_URL")
	if err != nil {
		return "", err
	}
	if base != "" && base != ProxyURL() {
		return "tokens and cost from its logs; no plan limits, as " + config.Tilde(claudeSettingsPath()) + " sends it to " + base + " (ANTHROPIC_BASE_URL)", nil
	}
	self, err := os.Executable()
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(self); err == nil {
		self = resolved
	}
	logPath := filepath.Join(config.LogDir(), "agentctl-usage.log")
	if la == nil {
		return "", errors.New("launch agent manager is not configured")
	}
	if err := la.Install(usageProxyPlist(), ProxyLabel, []string{self, "usage", "proxy"},
		map[string]string{"PATH": os.Getenv("PATH")}, logPath, 1, false); err != nil {
		return "", err
	}
	// Point Claude Code at it only once it answers, or Claude stops working.
	for i := 0; !ProxyUp(); i++ {
		if i == 50 {
			return "", fmt.Errorf("the usage proxy did not start, so Claude Code is left as it was (log: %s)", config.Tilde(logPath))
		}
		time.Sleep(100 * time.Millisecond)
	}
	if base == ProxyURL() {
		return how, nil
	}
	u := ProxyURL()
	if err := setClaudeSettingsEnv("ANTHROPIC_BASE_URL", &u); err != nil {
		return "", err
	}
	return how + " (new sessions; running ones go direct until they restart)", nil
}

// Uninstall disables Claude usage proxy and Antigravity statusLine tracking.
func Uninstall(la LaunchAgent) error {
	// Claude Code goes direct first, so it never points at a proxy that is gone.
	base, err := claudeSettingsEnv("ANTHROPIC_BASE_URL")
	if err != nil {
		return fmt.Errorf("%w (the usage proxy is left running, so Claude Code keeps working)", err)
	}
	if base == ProxyURL() {
		if err := setClaudeSettingsEnv("ANTHROPIC_BASE_URL", nil); err != nil {
			return err
		}
	}
	if runtime.GOOS == "darwin" {
		if la != nil {
			la.Bootout(ProxyLabel)
		}
		if err := os.Remove(usageProxyPlist()); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	agyErr := UninstallAgyTracking()
	offErr := config.WriteFileSafely(usageOffPath(), nil)
	if err := errors.Join(agyErr, offErr); err != nil {
		return err
	}
	fmt.Println("Stopped plan-limit tracking: new Claude Code sessions go direct to the API,\n" +
		"Antigravity's statusLine hook is removed, and agentctl usage stops updating\n" +
		"their limits. make install leaves it off; agentctl usage --install turns it on again.")
	return nil
}

func claudeSettingsPath() string { return filepath.Join(ClaudeConfigDir(), "settings.json") }

// claudeSettingsEnv is a variable in the env of Claude Code's user settings.
func claudeSettingsEnv(key string) (string, error) {
	data, err := os.ReadFile(claudeSettingsPath())
	if os.IsNotExist(err) {
		return "", nil
	} else if err != nil {
		return "", err
	}
	// Other values in env need not be strings.
	var s struct {
		Env map[string]json.RawMessage `json:"env"`
	}
	if err := json.Unmarshal(data, &s); err != nil {
		return "", fmt.Errorf("%s: %w", config.Tilde(claudeSettingsPath()), err)
	}
	var v string
	if raw, ok := s.Env[key]; ok && json.Unmarshal(raw, &v) != nil {
		return "", fmt.Errorf("%s: env.%s is not a string", config.Tilde(claudeSettingsPath()), key)
	}
	return v, nil
}

// setClaudeSettingsEnv sets (or with nil removes) a variable in the env of
// Claude Code's user settings, and keeps the rest of the file as it was. A
// settings.json that links into a dotfiles repo is written where it points,
// so the link stays.
func setClaudeSettingsEnv(key string, value *string) error {
	path := claudeSettingsPath()
	if p, err := filepath.EvalSymlinks(path); err == nil {
		path = p
	}
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	out, err := setJSONEnv(data, key, value)
	if err != nil {
		return fmt.Errorf("%s: %w", config.Tilde(path), err)
	}
	return config.WriteFileSafely(path, out)
}

type jsonField struct {
	key   string
	value json.RawMessage
}

// jsonFields reads a JSON object as its fields in their order.
func jsonFields(data []byte) ([]jsonField, error) {
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, nil
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, errors.New("not a JSON object")
	}
	var fields []jsonField
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return nil, err
		}
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return nil, err
		}
		fields = append(fields, jsonField{t.(string), v})
	}
	return fields, nil
}

func setJSONField(fields []jsonField, key string, value json.RawMessage) []jsonField {
	i := slices.IndexFunc(fields, func(f jsonField) bool { return f.key == key })
	switch {
	case value == nil && i >= 0:
		return slices.Delete(fields, i, i+1)
	case value == nil:
		return fields
	case i >= 0:
		fields[i].value = value
		return fields
	}
	return append(fields, jsonField{key, value})
}

func marshalFields(fields []jsonField) []byte {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, f := range fields {
		if i > 0 {
			b.WriteByte(',')
		}
		k, _ := json.Marshal(f.key)
		b.Write(k)
		b.WriteByte(':')
		b.Write(f.value)
	}
	b.WriteByte('}')
	return b.Bytes()
}

// setJSONEnv sets env[key] in a settings file, keeping the order of the
// other fields. An env that ends up empty is removed.
func setJSONEnv(data []byte, key string, value *string) ([]byte, error) {
	fields, err := jsonFields(data)
	if err != nil {
		return nil, err
	}
	var env []jsonField
	if i := slices.IndexFunc(fields, func(f jsonField) bool { return f.key == "env" }); i >= 0 {
		if env, err = jsonFields(fields[i].value); err != nil {
			return nil, fmt.Errorf("env: %w", err)
		}
	}
	var raw json.RawMessage
	if value != nil {
		raw, _ = json.Marshal(*value)
	}
	env = setJSONField(env, key, raw)
	var envRaw json.RawMessage
	if len(env) > 0 {
		envRaw = marshalFields(env)
	}
	fields = setJSONField(fields, "env", envRaw)
	// Compact first: Indent keeps the old line breaks of the values.
	var compact, out bytes.Buffer
	if err := json.Compact(&compact, marshalFields(fields)); err != nil {
		return nil, err
	}
	if err := json.Indent(&out, compact.Bytes(), "", "  "); err != nil {
		return nil, err
	}
	out.WriteByte('\n')
	return out.Bytes(), nil
}

// CheckProxy checks the usage proxy when Claude Code is set to use it:
// without it Claude Code cannot reach the API.
func CheckProxy(d DoctorReporter) {
	if base, _ := claudeSettingsEnv("ANTHROPIC_BASE_URL"); base != ProxyURL() {
		return
	}
	d.Section("Usage proxy (Claude plan limits, agentctl usage)")
	if ProxyUp() {
		d.OK("Claude Code goes through it on " + ProxyURL())
	} else {
		d.Fail("not running, so Claude Code cannot reach the API",
			"agentctl usage --install, or --uninstall to go direct (log: ~/Library/Logs/agentctl-usage.log)")
	}
}
