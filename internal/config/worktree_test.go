package config

import (
	"os"
	"strings"
	"testing"
)

// ForgetSetting takes one key out and keeps the rest; a file with nothing
// left goes.
func TestForgetSetting(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	wt := t.TempDir()
	if err := ForgetSetting(wt, "autonomy"); err != nil {
		t.Errorf("no file: %v", err)
	}
	if _, err := SaveWorktreeSettings(wt, map[string]any{"autonomy": "local", "auto_review_rounds": int64(2)}); err != nil {
		t.Fatal(err)
	}
	if err := ForgetSetting(wt, "autonomy"); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(WorktreeConfigFile(wt))
	if strings.Contains(string(data), "autonomy") || !strings.Contains(string(data), "auto_review_rounds = 2") {
		t.Errorf("file: %s", data)
	}
	if err := ForgetSetting(wt, "auto_review_rounds"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(WorktreeConfigFile(wt)); !os.IsNotExist(err) {
		t.Errorf("an empty file stays: %v", err)
	}
}
