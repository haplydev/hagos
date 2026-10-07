package main

import (
	"os"
	"path/filepath"
)

// Files agentctl writes in a worktree go through os.Root, so symlinks there
// can not lead outside it. A branch may check in a link where agentctl
// writes, like .env -> ../../main/.env, and the write would change that file.

// writeIn writes name (relative to dir), making its parent folders.
func writeIn(dir, name string, data []byte, perm os.FileMode) error {
	return inRoot(dir, func(root *os.Root) error {
		if err := root.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			return err
		}
		return root.WriteFile(name, data, perm)
	})
}

// readIn reads name (relative to dir).
func readIn(dir, name string) (data []byte, err error) {
	err = inRoot(dir, func(root *os.Root) error {
		data, err = root.ReadFile(name)
		return err
	})
	return data, err
}

// mkdirIn makes the folder name (relative to dir) and its parents.
func mkdirIn(dir, name string) error {
	return inRoot(dir, func(root *os.Root) error { return root.MkdirAll(name, 0o755) })
}

// removeIn removes name (relative to dir).
func removeIn(dir, name string) error {
	return inRoot(dir, func(root *os.Root) error { return root.Remove(name) })
}

func inRoot(dir string, f func(*os.Root) error) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	return f(root)
}
