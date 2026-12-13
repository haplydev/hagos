package harness

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/BurntSushi/toml"
)

// codexHome is $CODEX_HOME or ~/.codex.
func codexHome() string {
	if home := os.Getenv("CODEX_HOME"); home != "" {
		return home
	}
	h, _ := os.UserHomeDir()
	return filepath.Join(h, ".codex")
}

// codexExpand keeps a finished turn's steps on the screen. By default
// Codex folds them into one "Worked for" line when the turn ends, and the
// phone can only show what is on the screen, so the whole run was gone from
// it. Claude Code leaves them, which is why its runs read well there.
const codexExpand = "tui.collapse_turn_details=false"

// CodexArgs are the arguments every Codex agent gets: codexExpand, when
// this Codex knows the setting (an older one refuses to start with a key it
// does not know) and the user has not set it in Codex's own config.toml.
func CodexArgs() []string {
	if codexSetsCollapse(filepath.Join(codexHome(), "config.toml")) || !codexKnows(codexExpand) {
		return nil
	}
	return []string{"-c", codexExpand}
}

// codexSetsCollapse tells whether the config file sets
// tui.collapse_turn_details: then it is the user's choice.
func codexSetsCollapse(path string) bool {
	var c struct {
		TUI struct {
			Collapse *bool `toml:"collapse_turn_details"`
		} `toml:"tui"`
	}
	_, err := toml.DecodeFile(path, &c)
	return err == nil && c.TUI.Collapse != nil
}

// codexKnows asks Codex whether it takes the setting: it checks every -c
// before it runs a command, and features list is quick and does nothing.
var codexKnows = func(setting string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "codex", "-c", setting, "features", "list")
	cmd.WaitDelay = time.Second
	return cmd.Run() == nil
}
