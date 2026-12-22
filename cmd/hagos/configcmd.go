package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/devenv"
)

// configCmd prints the config Hagos uses here (defaults merged with every
// file that applies), or opens the home config in an editor.
//
//	hagos config            the current repo (or the home config outside one),
//	                           in a worktree with its own options (-c)
//	hagos config -r myapp   another repo
//	hagos config edit       open ~/.config/hagos/config.toml
func (a *app) configCmd(args []string) error {
	if len(args) > 0 {
		switch args[0] {
		case "edit":
			return editConfig()
		case "init":
			return a.configInit()
		}
		return errors.New("usage: hagos config [edit | init [--local] [--yes]] [--repo NAME]")
	}

	cfg, where := a.cfg, "outside a repo"
	if a.o.repo != "" {
		r, err := pickRepo(a.cfg, a.o.repo, Task{})
		if err != nil {
			return err
		}
		if cfg, err = config.Load(r); err != nil {
			return err
		}
		where = r.Name
	} else if a.r != nil {
		where = a.r.Name
	}

	fmt.Printf("# hagos config for %s\n", where)
	if len(cfg.Sources) == 0 {
		fmt.Println("# read from: (only defaults)")
	} else {
		fmt.Println("# read from, later wins:")
		for _, s := range cfg.Sources {
			fmt.Printf("#   %s\n", config.Tilde(s))
		}
	}
	if a.r != nil && a.o.repo == "" && !cfg.PortsSet {
		if ports := devenv.DetectPorts(a.r, cfg); len(ports) > 0 {
			fmt.Println("# [ports] is not set; found in the repo's env files:")
			for _, k := range config.SortedKeys(ports) {
				fmt.Printf("#   %s = %d\n", k, ports[k])
			}
		}
	}
	fmt.Printf("# autonomy: %s\n", cfg.AutonomyLine())
	for _, over := range cfg.OverAutonomy() {
		fmt.Printf("#   %s\n", over)
	}
	fmt.Printf("# plan_gate: %s\n", cfg.PlanGateLine())
	fmt.Println()

	fmt.Print(config.Format(cfg))
	return nil
}

func editConfig() error {
	path := filepath.Join(config.ConfigHome(), "config.toml")
	if _, err := os.Stat(path); os.IsNotExist(err) {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		starter := "# hagos config. All keys: examples/config.toml in the Hagos repo.\n\n# [repos.myapp]\n# dev = \"npm run dev\"\n"
		if err := os.WriteFile(path, []byte(starter), 0o644); err != nil {
			return err
		}
	}
	editor := config.FirstNonEmpty(os.Getenv("VISUAL"), os.Getenv("EDITOR"))
	var cmd *exec.Cmd
	if editor != "" {
		cmd = exec.Command("sh", "-c", editor+" "+config.ShellQuote(path))
	} else {
		cmd = exec.Command("open", "-t", path)
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}
