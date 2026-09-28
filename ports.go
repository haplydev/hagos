package main

import (
	"bufio"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const slotVar = "AGENTCTL_SLOT"

var envLine = regexp.MustCompile(`^\s*(export\s+)?([A-Za-z_][A-Za-z0-9_]*)\s*=\s*(.*)$`)

// readEnv parses a dotenv file (KEY=VALUE, optional "export", # comments).
func readEnv(path string) map[string]string {
	env := map[string]string{}
	f, err := os.Open(path)
	if err != nil {
		return env
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		m := envLine.FindStringSubmatch(sc.Text())
		if m == nil {
			continue
		}
		env[m[2]] = strings.Trim(strings.TrimSpace(m[3]), `"'`)
	}
	return env
}

// Ports for shared services (one Postgres, one Redis ...) must not be moved
// per worktree, so auto-detection skips them.
var sharedService = regexp.MustCompile(`(?i)PG|POSTGRES|DB|DATABASE|REDIS|MYSQL|MONGO|RABBIT|AMQP|KAFKA|SMTP|SFTP|SSH|ELASTIC|MEMCACHE`)

// detectPorts finds *_PORT / PORT variables in the primary checkout's env
// files and uses their values as base ports.
func detectPorts(r *Repo, cfg Config) map[string]int {
	ports := map[string]int{}
	files := append([]string{}, cfg.Copy...)
	files = append(files, cfg.EnvFile, ".env.example", ".env.sample", ".env.development")
	for _, name := range files {
		for k, v := range readEnv(filepath.Join(r.Primary, name)) {
			if k != "PORT" && !strings.HasSuffix(k, "_PORT") {
				continue
			}
			if sharedService.MatchString(k) {
				continue
			}
			if n, err := strconv.Atoi(v); err == nil && n >= 1024 && n < 65000 {
				if _, seen := ports[k]; !seen {
					ports[k] = n
				}
			}
		}
	}
	return ports
}

func portBusy(p int) bool {
	c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", p), 150*time.Millisecond)
	if err == nil {
		c.Close()
		return true
	}
	l, err := net.Listen("tcp", fmt.Sprintf(":%d", p))
	if err != nil {
		return true
	}
	l.Close()
	return false
}

// allocatePorts picks the lowest slot N >= 1 where base+N*stride is free for
// every port: not listening now, and not claimed by another worktree's env
// file (it may just be stopped).
func allocatePorts(r *Repo, cfg Config, bases map[string]int, skip string) (int, map[string]int, error) {
	claimed := map[int]bool{}
	slots := map[int]bool{}
	wts, _ := r.Worktrees()
	for _, wt := range wts {
		if wt.Path == skip {
			continue
		}
		env := readEnv(filepath.Join(wt.Path, cfg.EnvFile))
		if n, err := strconv.Atoi(env[slotVar]); err == nil {
			slots[n] = true
		}
		for k := range bases {
			if p, err := strconv.Atoi(env[k]); err == nil {
				claimed[p] = true
			}
		}
	}
	stride := max(cfg.PortStride, 1)
	for n := 1; n <= 200; n++ {
		if slots[n] {
			continue
		}
		ports := map[string]int{}
		ok := true
		for k, base := range bases {
			p := base + n*stride
			if p > 65535 || claimed[p] || portBusy(p) {
				ok = false
				break
			}
			ports[k] = p
		}
		if ok {
			return n, ports, nil
		}
	}
	return 0, nil, fmt.Errorf("no free port slot found for %v", sortedKeys(bases))
}

// writeEnv sets vars in a dotenv file: existing lines are updated in place
// (keeping "export"), new ones are appended in an agentctl block.
func writeEnv(path string, vars map[string]string) error {
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	if len(data) == 0 {
		lines = nil
	}
	useExport := false
	done := map[string]bool{}
	for i, line := range lines {
		m := envLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		if m[1] != "" {
			useExport = true
		}
		if v, ok := vars[m[2]]; ok {
			lines[i] = m[1] + m[2] + "=" + quoteEnv(v)
			done[m[2]] = true
		}
	}
	var added []string
	for _, k := range sortedKeys(vars) {
		if done[k] {
			continue
		}
		prefix := ""
		if useExport {
			prefix = "export "
		}
		added = append(added, prefix+k+"="+quoteEnv(vars[k]))
	}
	if len(added) > 0 {
		if len(lines) > 0 {
			lines = append(lines, "")
		}
		lines = append(lines, "# Set by agentctl for this worktree")
		lines = append(lines, added...)
	}
	return os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644)
}

func quoteEnv(v string) string {
	if strings.ContainsAny(v, " \t#\"'$") {
		return `"` + strings.ReplaceAll(v, `"`, `\"`) + `"`
	}
	return v
}

func copyFile(src, dst string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	info, _ := os.Stat(src)
	return os.WriteFile(dst, data, info.Mode().Perm())
}
