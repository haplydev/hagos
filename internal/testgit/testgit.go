// Package testgit makes git start faster in tests, which start it thousands
// of times.
package testgit

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// settings is for throwaway repos: no background clean-up and no flush to
// disk. The default branch is as in Xcode's git.
const settings = `[maintenance]
	auto = false
[gc]
	auto = 0
[receive]
	autogc = false
[core]
	fsync = none
[init]
	defaultBranch = main
`

// dir is where Fast and Copy keep what they make.
var dir string

// Path is a PATH with git and the system's own programs, and nothing that the
// user installed. It is the fast git after Fast.
var Path = "/usr/bin:/bin"

// Fast changes PATH and git's system settings for this process and what it
// starts. Call it in TestMain. shared is a folder where other processes of
// the same tests look for the repos that Copy makes, or "". The function it
// gives removes what it made.
func Fast(shared string) func() {
	tmp, err := os.MkdirTemp("", "hagos-test-git")
	if err != nil {
		panic(err)
	}
	dir = shared
	if dir == "" {
		dir = filepath.Join(tmp, "repos")
	}
	done := func() { os.RemoveAll(tmp) }

	// Not GIT_CONFIG_COUNT: git does not pass that on to the other side of a push.
	system := filepath.Join(tmp, "gitconfig")
	if err := os.WriteFile(system, []byte(settings), 0o644); err != nil {
		panic(err)
	}
	os.Setenv("GIT_CONFIG_SYSTEM", system)

	// What a new repo starts with: git's own has many sample hooks too.
	template := filepath.Join(tmp, "template")
	if err := os.MkdirAll(filepath.Join(template, "info"), 0o755); err != nil {
		panic(err)
	}
	if err := os.WriteFile(filepath.Join(template, "info", "exclude"), nil, 0o644); err != nil {
		panic(err)
	}
	os.Setenv("GIT_TEMPLATE_DIR", template)

	// On a Mac, /usr/bin/git only finds the git in Xcode and starts it. That
	// costs more than git itself, and most the first time in each new HOME.
	if runtime.GOOS != "darwin" {
		return done
	}
	out, err := exec.Command("/usr/bin/xcrun", "--find", "git").Output()
	if err != nil {
		return done
	}
	// A link, as the folder in Xcode has more programs than git.
	bin := filepath.Join(tmp, "bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		return done
	}
	if err := os.Symlink(strings.TrimSpace(string(out)), filepath.Join(bin, "git")); err != nil {
		return done
	}
	Path = bin + ":" + Path
	if git, err := exec.LookPath("git"); err == nil && git == "/usr/bin/git" {
		os.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	}
	return done
}

// Copy makes in dst what build makes in an empty folder, but runs build only
// the first time for each name, and then copies. Files that name the folder,
// such as the config with the path of origin, get the new path. All commits are
// from the same old date. It changes the environment for a moment, so it is not
// for parallel tests.
func Copy(t testing.TB, name, dst string, build func(dir string)) {
	t.Helper()
	if dir == "" {
		t.Fatal("call testgit.Fast in TestMain first")
	}
	made := filepath.Join(dir, name)
	if _, err := os.Stat(made); err != nil {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		// Beside it first: another process may make the same one now.
		tmp, err := os.MkdirTemp(dir, name+"-")
		if err != nil {
			t.Fatal(err)
		}
		defer os.RemoveAll(tmp)
		if tmp, err = filepath.EvalSymlinks(tmp); err != nil {
			t.Fatal(err)
		}
		withDates(func() { build(tmp) })
		if err := os.WriteFile(filepath.Join(tmp, pathFile), []byte(tmp), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(tmp, made); err != nil {
			if _, statErr := os.Stat(made); statErr != nil {
				t.Fatal(err)
			}
		}
	}

	if err := copyTree(made, dst); err != nil {
		t.Fatal(err)
	}
}

// withDates gives all commits that f makes one old date. The repo is for many
// tests, so it must not get the date that one of them has set.
func withDates(f func()) {
	for _, key := range []string{"GIT_AUTHOR_DATE", "GIT_COMMITTER_DATE"} {
		if old, ok := os.LookupEnv(key); ok {
			defer os.Setenv(key, old)
		} else {
			defer os.Unsetenv(key)
		}
		os.Setenv(key, "2026-01-01T00:00:00Z")
	}
	f()
}

// pathFile has the path a repo was made at, which git wrote in its files.
const pathFile = ".testgit-path"

func copyTree(src, dst string) error {
	was, err := os.ReadFile(filepath.Join(src, pathFile))
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	now, err := filepath.EvalSymlinks(dst)
	if err != nil {
		return err
	}

	return filepath.WalkDir(src, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.Name() == pathFile {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		to := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(to, 0o755)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}

		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		switch d.Name() {
		case ".git", "gitdir", "config":
			data = bytes.ReplaceAll(data, was, []byte(now))
		}
		if err := os.WriteFile(to, data, info.Mode().Perm()); err != nil {
			return err
		}
		// The same time as in git's index, or git reads the file again.
		return os.Chtimes(to, info.ModTime(), info.ModTime())
	})
}
