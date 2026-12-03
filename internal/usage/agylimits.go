package usage

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/hanse/agentctl/internal/config"
)

// Antigravity plan limits: agy does not write quota to transcript.jsonl, but
// its custom statusLine hook receives the live quota buckets (gemini-5h,
// gemini-weekly, 3p-5h, 3p-weekly) on stdin as JSON.

// AgyStatusLineArg is the subcommand arg for `agentctl usage agy-statusline`.
const AgyStatusLineArg = "agy-statusline"

func agyLimitsPath() string { return filepath.Join(config.StateDir(), "agy-limits.json") }

// LoadAgyLimits reads saved Antigravity plan limits.
func LoadAgyLimits() ([]PlanLimits, error) {
	data, err := os.ReadFile(agyLimitsPath())
	if err != nil {
		return nil, err
	}
	var limits []PlanLimits
	if err := json.Unmarshal(data, &limits); err != nil {
		return nil, err
	}
	return limits, nil
}

type agyQuotaBucket struct {
	RemainingFraction *float64 `json:"remaining_fraction"`
	ResetTime         string   `json:"reset_time"`
	ResetInSeconds    *float64 `json:"reset_in_seconds"`
	Disabled          bool     `json:"disabled"`
}

// AgyLimitsFromStatusLine parses the quota object from an Antigravity
// statusLine stdin payload into one PlanLimits per active quota pool.
func AgyLimitsFromStatusLine(data []byte, now time.Time) ([]PlanLimits, bool) {
	var payload struct {
		Quota map[string]agyQuotaBucket `json:"quota"`
	}
	if json.Unmarshal(data, &payload) != nil || len(payload.Quota) == 0 {
		return nil, false
	}
	byPool := map[string]map[string]PlanWindow{}
	for key, b := range payload.Quota {
		if b.Disabled || b.RemainingFraction == nil {
			continue
		}
		pool, rawWin := splitAgyBucketKey(key)
		win := normalizeAgyWindow(rawWin)
		if win == "" {
			continue
		}
		used := math.Round(max(0, min(100, (1-*b.RemainingFraction)*100))*100) / 100
		var resetsAt time.Time
		if b.ResetTime != "" {
			if t, err := time.Parse(time.RFC3339Nano, b.ResetTime); err == nil {
				resetsAt = t
			}
		}
		if resetsAt.IsZero() && b.ResetInSeconds != nil && *b.ResetInSeconds > 0 && *b.ResetInSeconds < 1e9 {
			resetsAt = now.Add(time.Duration(*b.ResetInSeconds * float64(time.Second))).Truncate(time.Second)
		}
		if byPool[pool] == nil {
			byPool[pool] = map[string]PlanWindow{}
		}
		byPool[pool][win] = PlanWindow{Name: win, Used: used, ResetsAt: resetsAt}
	}
	if len(byPool) == 0 {
		return nil, false
	}
	pools := slices.SortedFunc(maps.Keys(byPool), func(a, b string) int {
		if d := agyPoolOrder(a) - agyPoolOrder(b); d != 0 {
			return d
		}
		return strings.Compare(a, b)
	})
	limits := make([]PlanLimits, 0, len(pools))
	for _, pool := range pools {
		wins := slices.SortedFunc(maps.Values(byPool[pool]), func(a, b PlanWindow) int {
			if d := windowMinutes(a.Name) - windowMinutes(b.Name); d != 0 {
				return d
			}
			return strings.Compare(a.Name, b.Name)
		})
		limits = append(limits, PlanLimits{
			Tool:    ToolAntigravity,
			Plan:    pool,
			Seen:    now,
			Windows: wins,
		})
	}
	return limits, true
}

func splitAgyBucketKey(key string) (pool, window string) {
	key = strings.TrimSpace(key)
	i := strings.LastIndex(key, "-")
	if i <= 0 || i == len(key)-1 {
		return "", key
	}
	return key[:i], key[i+1:]
}

func normalizeAgyWindow(w string) string {
	switch strings.ToLower(strings.TrimSpace(w)) {
	case "weekly", "week":
		return "7d"
	case "daily", "day":
		return "1d"
	default:
		return strings.ToLower(strings.TrimSpace(w))
	}
}

func agyPoolOrder(pool string) int {
	switch strings.ToLower(pool) {
	case "":
		return 0
	case "gemini":
		return 1
	case "3p":
		return 2
	default:
		return 3
	}
}

// RunAgyStatusLine reads one Antigravity statusLine JSON payload from r and
// saves its quota snapshot. It prints nothing and always returns nil so agy's
// statusLine circuit breaker never trips.
func RunAgyStatusLine(r io.Reader, now time.Time) error {
	data, err := io.ReadAll(io.LimitReader(r, 1<<20))
	if err != nil {
		return nil
	}
	limits, ok := AgyLimitsFromStatusLine(data, now)
	if !ok {
		return nil
	}
	if prev, err := LoadAgyLimits(); err == nil && agyLimitsUnchanged(prev, limits, now) {
		return nil
	}
	out, err := json.Marshal(limits)
	if err != nil {
		return nil
	}
	_ = config.WriteFileSafely(agyLimitsPath(), out)
	return nil
}

// agyLimitsUnchanged avoids rewriting agy-limits.json on every 300ms
// statusLine tick while quota is steady, still refreshing Seen once a minute.
func agyLimitsUnchanged(prev, cur []PlanLimits, now time.Time) bool {
	if len(prev) == 0 || len(prev) != len(cur) {
		return false
	}
	if d := now.Sub(prev[0].Seen); d < 0 || d >= time.Minute {
		return false
	}
	for i := range prev {
		if prev[i].Tool != cur[i].Tool || prev[i].Plan != cur[i].Plan || prev[i].Status != cur[i].Status || len(prev[i].Windows) != len(cur[i].Windows) {
			return false
		}
		for j := range prev[i].Windows {
			pw, cw := prev[i].Windows[j], cur[i].Windows[j]
			if pw.Name != cw.Name || pw.Status != cw.Status || math.Abs(pw.Used-cw.Used) > 0.01 {
				return false
			}
			if pw.ResetsAt.IsZero() != cw.ResetsAt.IsZero() {
				return false
			}
			if !pw.ResetsAt.IsZero() {
				diff := pw.ResetsAt.Sub(cw.ResetsAt)
				if diff < 0 {
					diff = -diff
				}
				if diff > 10*time.Second {
					return false
				}
			}
		}
	}
	return true
}

func agyStatusLineCommand(bin string) string {
	return config.ShellQuote(bin) + " usage " + AgyStatusLineArg
}

func isAgyStatusLineCommand(cmd string) bool {
	return strings.HasSuffix(strings.TrimSpace(cmd), " usage "+AgyStatusLineArg)
}

func agyStatusLineBinary(cmd string) string {
	prefix, ok := strings.CutSuffix(strings.TrimSpace(cmd), " usage "+AgyStatusLineArg)
	if !ok {
		return ""
	}
	prefix = strings.TrimSpace(prefix)
	if len(prefix) >= 2 && prefix[0] == '\'' && prefix[len(prefix)-1] == '\'' {
		return strings.ReplaceAll(prefix[1:len(prefix)-1], `'\''`, `'`)
	}
	return prefix
}

type agyStatusLineConfig struct {
	Type             string `json:"type"`
	Command          string `json:"command"`
	Enabled          bool   `json:"enabled"`
	StackWithDefault bool   `json:"stack_with_default"`
}

type agyStatusLineInfo struct {
	ours             bool
	other            bool
	command          string
	enabled          bool
	stackWithDefault bool
	typ              string
}

func readAgyStatusLine() (agyStatusLineInfo, error) {
	data, err := os.ReadFile(AgySettingsPath())
	if os.IsNotExist(err) {
		return agyStatusLineInfo{}, nil
	} else if err != nil {
		return agyStatusLineInfo{}, err
	}
	fields, err := jsonFields(data)
	if err != nil {
		return agyStatusLineInfo{}, fmt.Errorf("%s: %w", config.Tilde(AgySettingsPath()), err)
	}
	i := slices.IndexFunc(fields, func(f jsonField) bool { return f.key == "statusLine" })
	if i < 0 || string(bytes.TrimSpace(fields[i].value)) == "null" {
		return agyStatusLineInfo{}, nil
	}
	var sl struct {
		Type             string `json:"type"`
		Command          string `json:"command"`
		Enabled          *bool  `json:"enabled"`
		StackWithDefault bool   `json:"stack_with_default"`
	}
	if err := json.Unmarshal(fields[i].value, &sl); err != nil {
		return agyStatusLineInfo{other: true}, nil
	}
	cmd := strings.TrimSpace(sl.Command)
	if !isAgyStatusLineCommand(cmd) {
		return agyStatusLineInfo{other: true, command: cmd}, nil
	}
	enabled := true
	if sl.Enabled != nil {
		enabled = *sl.Enabled
	}
	return agyStatusLineInfo{
		ours:             true,
		command:          cmd,
		enabled:          enabled,
		stackWithDefault: sl.StackWithDefault,
		typ:              sl.Type,
	}, nil
}

func setAgyStatusLine(cfg *agyStatusLineConfig) error {
	path := AgySettingsPath()
	if p, err := filepath.EvalSymlinks(path); err == nil {
		path = p
	}
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	var raw json.RawMessage
	if cfg != nil {
		raw, err = json.Marshal(*cfg)
		if err != nil {
			return err
		}
	}
	out, err := setJSONTopField(data, "statusLine", raw)
	if err != nil {
		return fmt.Errorf("%s: %w", config.Tilde(path), err)
	}
	return config.WriteFileSafelyMode(path, out, 0o600)
}

func setJSONTopField(data []byte, key string, value json.RawMessage) ([]byte, error) {
	fields, err := jsonFields(data)
	if err != nil {
		return nil, err
	}
	fields = setJSONField(fields, key, value)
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

// InstallAgyTracking configures Antigravity's statusLine hook to save quota
// snapshots for `agentctl usage`, leaving any user-configured statusLine alone.
func InstallAgyTracking() (string, error) {
	const how = "tokens and cost from its logs, plan limits through its statusLine"
	info, err := readAgyStatusLine()
	if err != nil {
		return "", err
	}
	if info.other {
		return "tokens and cost from its logs; no plan limits, as " + config.Tilde(AgySettingsPath()) + " already sets statusLine", nil
	}
	self, err := os.Executable()
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(self); err == nil {
		self = resolved
	}
	want := agyStatusLineCommand(self)
	if info.ours && info.command == want && info.enabled && info.stackWithDefault && info.typ == "command" {
		return how, nil
	}
	cfg := agyStatusLineConfig{
		Type:             "command",
		Command:          want,
		Enabled:          true,
		StackWithDefault: true,
	}
	if err := setAgyStatusLine(&cfg); err != nil {
		return "", err
	}
	if info.ours {
		return how, nil
	}
	return how + " (new sessions; running ones start reporting after restart)", nil
}

// UninstallAgyTracking removes agentctl's statusLine hook from Antigravity settings.
func UninstallAgyTracking() error {
	info, err := readAgyStatusLine()
	if err != nil {
		return err
	}
	if !info.ours {
		return nil
	}
	return setAgyStatusLine(nil)
}

// CheckAgyStatusLine checks Antigravity's statusLine hook when agentctl installed it.
func CheckAgyStatusLine(d DoctorReporter) {
	info, err := readAgyStatusLine()
	if err != nil || !info.ours {
		return
	}
	d.Section("Antigravity usage (plan limits, agentctl usage)")
	if !info.enabled {
		d.Warn("statusLine is disabled in "+config.Tilde(AgySettingsPath()), "agentctl usage --install, or --uninstall to remove it")
		return
	}
	bin := agyStatusLineBinary(info.command)
	self, _ := os.Executable()
	if resolved, err := filepath.EvalSymlinks(self); err == nil {
		self = resolved
	}
	if _, err := os.Stat(bin); err != nil {
		d.Fail("statusLine runs "+config.Tilde(bin)+", which does not exist", "agentctl usage --install, or --uninstall to remove it")
	} else if self != "" && !config.SamePath(bin, self) {
		d.Warn("statusLine runs "+config.Tilde(bin)+", not this build ("+config.Tilde(self)+")", "agentctl usage --install")
	} else {
		d.OK("Antigravity reports plan limits through its statusLine")
	}
}
