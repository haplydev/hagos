package usage

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"
)

// codexLog writes a Codex log with limits last seen at seen (zero: none),
// changed at mod.
func codexLog(t *testing.T, dir, name string, used int, seen, mod time.Time) string {
	t.Helper()

	limits := "null"
	if !seen.IsZero() {
		limits = fmt.Sprintf(`{"primary":{"used_percent":%d,"window_minutes":300,"resets_at":1795698039},"plan_type":"plus"}`, used)
	}
	path := writeLog(t, dir, name, fmt.Sprintf(
		`{"timestamp":%q,"type":"event_msg","payload":{"type":"token_count","rate_limits":%s}}`, seen.Format(time.RFC3339Nano), limits))
	if err := os.Chtimes(path, mod, mod); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestLimitsReader checks the reader against Collect, which reads every log.
func TestLimitsReader(t *testing.T) {
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	ago := func(minutes int) time.Time { return now.Add(-time.Duration(minutes) * time.Minute) }

	// The reader takes this many logs at a time, before it looks if it can stop.
	batch := runtime.NumCPU()

	tests := []struct {
		name  string
		write func(t *testing.T, dir string)
		want  int // percent used, -1: no Codex limits
	}{
		{"no logs", func(*testing.T, string) {}, -1},
		{"no log has limits", func(t *testing.T, dir string) {
			for i := range 40 {
				codexLog(t, dir, fmt.Sprintf("%d.jsonl", i), 0, time.Time{}, ago(i))
			}
		}, -1},
		{"the newest log has none", func(t *testing.T, dir string) {
			for i := range 40 {
				codexLog(t, dir, fmt.Sprintf("%d.jsonl", i), 0, time.Time{}, ago(i))
			}
			codexLog(t, dir, "old.jsonl", 7, ago(100), ago(100))
			codexLog(t, dir, "older.jsonl", 8, ago(200), ago(200))
		}, 7},
		{"a log changed later has older limits", func(t *testing.T, dir string) {
			for i := range batch {
				codexLog(t, dir, fmt.Sprintf("a%d.jsonl", i), 1, ago(300), ago(0))
			}
			codexLog(t, dir, "b.jsonl", 2, ago(20), ago(10))
		}, 2},
		{"a file system with whole seconds", func(t *testing.T, dir string) {
			for i := range batch {
				codexLog(t, dir, fmt.Sprintf("a%d.jsonl", i), 1, now.Add(100*time.Millisecond), now)
			}
			codexLog(t, dir, "b.jsonl", 2, now.Add(900*time.Millisecond), now)
		}, 2},
		{"a fork with the same limits", func(t *testing.T, dir string) {
			for i := range batch {
				codexLog(t, dir, fmt.Sprintf("b/%d.jsonl", i), 2, ago(10), ago(0))
			}
			codexLog(t, dir, "a/session.jsonl", 1, ago(10), ago(10))
		}, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			state, dir := t.TempDir(), t.TempDir()
			t.Setenv("XDG_STATE_HOME", state)
			writeLog(t, filepath.Dir(claudeLimitsPath()), filepath.Base(claudeLimitsPath()), `{"tool":"claude-code","windows":[]}`)
			writeLog(t, filepath.Dir(agyLimitsPath()), filepath.Base(agyLimitsPath()), `[{"tool":"antigravity","windows":[]}]`)
			tt.write(t, dir)

			sources := []Source{{Tool: ToolCodex, Dir: dir, Parse: CodexUsage}}

			var r LimitsReader
			got := r.Read(sources)
			again := r.Read(sources)

			_, want := Collect(sources, filepath.Join(state, "cache.json"))
			if !reflect.DeepEqual(got, want) || !reflect.DeepEqual(again, want) {
				t.Errorf("limits = %+v, then %+v, Collect has %+v", got, again, want)
			}

			used := -1
			for _, l := range got {
				if l.Tool == ToolCodex {
					used = int(l.Windows[0].Used)
				}
			}
			if used != tt.want {
				t.Errorf("codex used = %d, want %d", used, tt.want)
			}
		})
	}
}

func TestLimitsReaderReadsOnlyWhatIsNew(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)

	// More logs than it reads at a time, on any machine.
	for i := range 1000 {
		at := now.Add(-time.Duration(i+1) * time.Hour)
		codexLog(t, dir, fmt.Sprintf("%d.jsonl", i), 50, at, at)
	}

	var mu sync.Mutex
	var read []string
	sources := []Source{
		{Tool: ToolCodex, Dir: dir, Parse: func(p string) FileUsage {
			mu.Lock()
			defer mu.Unlock()
			read = append(read, filepath.Base(p))
			return CodexUsage(p)
		}},
		{Tool: ToolClaude, Dir: dir, Parse: ClaudeUsage, Match: func(p string) bool {
			t.Errorf("looked at %s: Claude's logs have no limits", p)
			return false
		}},
	}

	var r LimitsReader
	step := func(what string, used float64, want func(read []string) bool) {
		t.Helper()
		read = nil

		limits := r.Read(sources)

		if len(limits) != 1 || limits[0].Windows[0].Used != used {
			t.Errorf("%s: limits = %+v, want %v%% used", what, limits, used)
		}
		if !want(read) {
			t.Errorf("%s: read %d logs: %v", what, len(read), read)
		}
	}
	only := func(names ...string) func([]string) bool {
		return func(read []string) bool { return slices.Equal(read, names) }
	}

	step("first", 50, func(read []string) bool { return len(read) > 0 && len(read) < 1000 })
	step("nothing new", 50, only())

	path := codexLog(t, dir, "0.jsonl", 60, now, now)
	step("a log grew", 60, only("0.jsonl"))

	later := now.Add(time.Hour)
	codexLog(t, dir, "new.jsonl", 70, later, later)
	step("a new log", 70, only("new.jsonl"))

	for _, p := range []string{path, filepath.Join(dir, "new.jsonl")} {
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
	}
	step("logs are gone", 50, func(read []string) bool { return len(read) < 1000 })
	if _, ok := r.logs[path]; ok {
		t.Error("a log that is gone is still in memory")
	}
}
