package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseAgyModels(t *testing.T) {
	out := strings.Join([]string{
		"gemini-4-neon-high\tGemini 4 Neon (High)",
		"gemini-4-neon-xhigh\tGemini 4 Neon (XHigh)",
		"gemini-4-neon-medium\tGemini 4 Neon (Medium)",
		"gemini-4-neon-low\tGemini 4 Neon (Low)",
		"gemini-pro-orchestrator-neon\tOrchestrator (Neon)",
		"gemini-3.8-flash-high\tGemini 3.8 Flash (High)",
		"gemini-3.8-flash-low\tGemini 3.8 Flash (Low)",
		"claude-opus-5-5-low\tClaude Opus 5.5 (Low)",
		"claude-opus-5-5-high\tClaude Opus 5.5 (High)",
		"claude-sonnet-5-5-medium\tClaude Sonnet 5.5 (Medium)",
		"gpt-oss-120b-medium\tGPT-OSS 120B (Medium)",
		"custom-model\tCustom Model",
	}, "\n") + "\n"
	want := strings.Join([]string{
		"google/gemini-4-neon",
		"google/gemini-pro-orchestrator-neon",
		"google/gemini-3.8-flash",
		"anthropic/claude-opus-5-5",
		"anthropic/claude-sonnet-5-5",
		"openai/gpt-oss-120b",
		"custom-model",
	}, ",")
	if got := strings.Join(parseAgyModels(out), ","); got != want {
		t.Errorf("parseAgyModels =\n %q\nwant\n %q", got, want)
	}
	if got := parseAgyModels(""); len(got) != 0 {
		t.Errorf("empty output gave %q", got)
	}
}

func writeAgyConv(t *testing.T, home, id, ws, title string, updatedAt time.Time, compact, full []string) string {
	t.Helper()
	logsDir := filepath.Join(home, ".gemini", "antigravity-cli", "brain", id, ".system_generated", "logs")
	if err := os.MkdirAll(logsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	compactPath := filepath.Join(logsDir, "transcript.jsonl")
	if err := os.WriteFile(compactPath, []byte(strings.Join(compact, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if len(full) > 0 {
		if err := os.WriteFile(filepath.Join(logsDir, "transcript_full.jsonl"), []byte(strings.Join(full, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cacheDir := filepath.Join(home, ".gemini", "antigravity-cli", "cache")
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		t.Fatal(err)
	}
	metaPath := filepath.Join(cacheDir, "conversation_metadata.json")
	doc := map[string]any{"conversations": map[string]any{}}
	if data, err := os.ReadFile(metaPath); err == nil {
		_ = json.Unmarshal(data, &doc)
	}
	convs := doc["conversations"].(map[string]any)
	uri := (&url.URL{Scheme: "file", Path: ws}).String()
	convs[id] = map[string]any{
		"summary": map[string]any{
			"ID":            id,
			"Title":         title,
			"UpdatedAt":     updatedAt.UTC().Format(time.RFC3339Nano),
			"WorkspaceURIs": []string{uri},
		},
	}
	data, _ := json.MarshalIndent(doc, "", "  ")
	if err := os.WriteFile(metaPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return compactPath
}

func TestAgyCostTitleAndReply(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	wt := filepath.Join(home, "dev", "my repo", ".worktrees", "eng-1")
	other := filepath.Join(home, "dev", "other")
	os.MkdirAll(wt, 0o755)
	os.MkdirAll(other, 0o755)

	now := time.Now()
	writeAgyConv(t, home, "conv-old", wt, "Older topic", now.Add(-time.Hour), []string{
		`{"step_index":0,"type":"USER_INPUT","created_at":"2026-11-26T10:00:00Z","content":"<USER_REQUEST>\ninitial\n</USER_REQUEST>"}`,
		// Gemini 4 Neon: 1M in $3 + 0.1M out $1.50 + 1M cache read $0.15 = $4.65
		`{"step_index":1,"type":"PLANNER_RESPONSE","created_at":"2026-11-26T10:00:05Z","model":"gemini-4-neon-high","input_tokens":1000000,"cache_read_tokens":1000000,"output_tokens":100000,"content":"done"}`,
	}, nil)
	writeAgyConv(t, home, "conv-new", wt, "Fix checkout totals", now, []string{
		`{"step_index":0,"type":"USER_INPUT","created_at":"2026-11-26T11:00:00Z","content":"<USER_REQUEST>\nexplain it\n</USER_REQUEST>"}`,
		// Claude Opus 5.5 via agy: 0.5M in $2 + 0.1M out $2 + 0.5M cache read $0.10 = $4.10
		`{"step_index":1,"type":"PLANNER_RESPONSE","created_at":"2026-11-26T11:00:05Z","model":"claude-opus-5-5-high","input_tokens":500000,"cache_read_tokens":500000,"output_tokens":100000,"content":"truncated..."}`,
	}, []string{
		`{"step_index":0,"type":"USER_INPUT","created_at":"2026-11-26T11:00:00Z","content":"<USER_REQUEST>\nexplain it\n</USER_REQUEST>"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","created_at":"2026-11-26T11:00:02Z","model":"claude-opus-5-5-high","content":"Let me check."}`,
		`{"step_index":2,"type":"PLANNER_RESPONSE","created_at":"2026-11-26T11:00:05Z","model":"claude-opus-5-5-high","content":"Full answer from transcript_full."}`,
	})
	writeAgyConv(t, home, "conv-other", other, "Unrelated work", now.Add(time.Minute), []string{
		`{"step_index":1,"type":"PLANNER_RESPONSE","created_at":"2026-11-26T11:01:00Z","model":"gemini-4-neon-high","input_tokens":9000000,"output_tokens":1000000}`,
	}, nil)

	// Per-worktree cost sums conv-old ($4.65) + conv-new ($4.10) = $8.75, excluding conv-other.
	cc := &costCache{Files: map[string]fileCost{}}
	usd, ok := cc.worktreeCost(wt)
	if !ok || usd < 8.74 || usd > 8.76 {
		t.Errorf("worktreeCost = %.4f, %v; want 8.75", usd, ok)
	}

	// Title falls back to newest Antigravity conversation when there is no .agentctl/task.
	if got := describeWork("agy", "agy -i", wt); got != "Fix checkout totals" {
		t.Errorf("describeWork = %q, want %q", got, "Fix checkout totals")
	}

	// lastReply prefers transcript_full.jsonl and returns the final PLANNER_RESPONSE after our prompt.
	if got := lastReply("agy", wt, "explain it", now.Add(-time.Minute)); got != "Full answer from transcript_full." {
		t.Errorf("lastReply = %q", got)
	}
	if got := lastReply("agy", wt, "something not sent", now.Add(-time.Minute)); got != "" {
		t.Errorf("lastReply for unknown prompt = %q, want empty", got)
	}
	if got := latestReply("agy", wt, ""); got == nil || got.Text != "Full answer from transcript_full." || got.At == nil {
		t.Errorf("latestReply = %+v", got)
	}

	// Lookup through a symlink resolves to the same cached workspace entry.
	link := filepath.Join(home, "wt-link")
	if err := os.Symlink(wt, link); err != nil {
		t.Fatal(err)
	}
	if got := agyTitle(link); got != "Fix checkout totals" {
		t.Errorf("agyTitle via symlink = %q", got)
	}
}

func TestAskAgyReadOnlyPermissions(t *testing.T) {
	dir := t.TempDir()
	argsFile := filepath.Join(dir, "args.txt")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > " + shellQuote(argsFile) + "\nprintf '{\"status\":\"SUCCESS\",\"response\":\"ok\"}\\n'\n"
	if err := os.WriteFile(filepath.Join(dir, "agy"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	got, err := askAgy(context.Background(), dir, "study repo", io.Discard)
	if err != nil || got != "ok" {
		t.Fatalf("askAgy = %q, %v", got, err)
	}
	data, _ := os.ReadFile(argsFile)
	args := string(data)
	for _, want := range []string{"--disable-slash-commands", "--settings", `command(*)`, `write_file(*)`, `read_url(*)`, `execute_url(*)`, `download_url(*)`, `mcp(*)`, `unsandboxed(*)`} {
		if !strings.Contains(args, want) {
			t.Errorf("askAgy args missing %q:\n%s", want, args)
		}
	}
}

func TestAgyResult(t *testing.T) {
	if got, err := agyResult("/x", []byte(`{"conversation_id":"1","status":"SUCCESS","response":"ok\n"}`), nil); err != nil || got != "ok\n" {
		t.Errorf("success: %q, %v", got, err)
	}
	fail := errors.New("exit status 1")
	out := "error: bad model\n{\"conversation_id\":\"\",\"status\":\"ERROR\",\"error\":\"model x not recognized\"}\n"
	_, err := agyResult("/x", []byte(out), fail)
	for _, want := range []string{"exit status 1", "model x not recognized", "agy -p hi"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("error lacks %q: %v", want, err)
		}
	}
	if _, err := agyResult("/x", []byte("Not logged in\n"), fail); err == nil || !strings.Contains(err.Error(), "Not logged in") {
		t.Errorf("plain stdout lost: %v", err)
	}
}

func TestHelperHarnessAndReviewFallback(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	if got := helperHarness(defaultConfig()); got != "" {
		t.Errorf("no tools: helperHarness = %q", got)
	}
	mk := func(name string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	mk("agy")
	if got := helperHarness(defaultConfig()); got != "agy" {
		t.Errorf("only agy: helperHarness = %q, want agy", got)
	}
	if got := defaultReviewKind("agy"); got != "agy" {
		t.Errorf("only agy: defaultReviewKind = %q, want agy", got)
	}
	mk("claude")
	if got := helperHarness(defaultConfig()); got != "claude" {
		t.Errorf("default claude-code: helperHarness = %q, want claude", got)
	}
	agyCfg := defaultConfig()
	agyCfg.Harness = "antigravity"
	if got := helperHarness(agyCfg); got != "agy" {
		t.Errorf("configured antigravity: helperHarness = %q, want agy", got)
	}
	if got := defaultReviewKind("agy"); got != "claude" {
		t.Errorf("agy with claude: defaultReviewKind = %q, want claude", got)
	}
	mk("codex")
	if got := defaultReviewKind("agy"); got != "codex" {
		t.Errorf("agy with codex: defaultReviewKind = %q, want codex", got)
	}
	if got := defaultReviewKind("codex"); got != "claude" {
		t.Errorf("codex with claude: defaultReviewKind = %q, want claude", got)
	}
}

func TestAgyTrustTildeAndDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	repo := filepath.Join(home, "dev", "myapp")
	wt := filepath.Join(repo, ".worktrees", "feat")
	os.MkdirAll(wt, 0o755)
	os.MkdirAll(filepath.Join(home, ".gemini", "antigravity-cli"), 0o755)
	os.WriteFile(agySettingsPath(), []byte(`{"trustedWorkspaces":["~/dev"]}`), 0o600)

	agyTrust(repo, wt, true)
	var m map[string]any
	data, _ := os.ReadFile(agySettingsPath())
	json.Unmarshal(data, &m)
	if fmt.Sprint(m["trustedWorkspaces"]) != fmt.Sprint([]any{"~/dev", wt}) {
		t.Errorf("tilde parent trust failed: %v", m)
	}

	// agyTrustDir creates settings.json when absent and avoids duplicates.
	home2 := t.TempDir()
	t.Setenv("HOME", home2)
	cloned := filepath.Join(home2, "dev", "cloned")
	os.MkdirAll(cloned, 0o755)
	if err := agyTrustDir(cloned); err != nil {
		t.Fatal(err)
	}
	if err := agyTrustDir(cloned); err != nil {
		t.Fatal(err)
	}
	m = nil
	data, _ = os.ReadFile(agySettingsPath())
	json.Unmarshal(data, &m)
	if fmt.Sprint(m["trustedWorkspaces"]) != fmt.Sprint([]any{cloned}) {
		t.Errorf("agyTrustDir = %v", m)
	}
}
