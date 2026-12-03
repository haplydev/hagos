package git

import (
	"os"
	"path/filepath"
)

// Files agentctl writes in a worktree go through os.Root, so symlinks there
// can not lead outside it. A branch may check in a link where agentctl
// writes, like .env -> ../../main/.env, and the write would change that file.

// WriteIn writes name (relative to dir), making its parent folders.
func WriteIn(dir, name string, data []byte, perm os.FileMode) error {
	return InRoot(dir, func(root *os.Root) error {
		if err := root.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			return err
		}
		return root.WriteFile(name, data, perm)
	})
}

// ReadIn reads name (relative to dir).
func ReadIn(dir, name string) (data []byte, err error) {
	err = InRoot(dir, func(root *os.Root) error {
		data, err = root.ReadFile(name)
		return err
	})
	return data, err
}

// MkdirIn makes the folder name (relative to dir) and its parents.
func MkdirIn(dir, name string) error {
	return InRoot(dir, func(root *os.Root) error { return root.MkdirAll(name, 0o755) })
}

// RemoveIn removes name (relative to dir).
func RemoveIn(dir, name string) error {
	return InRoot(dir, func(root *os.Root) error { return root.Remove(name) })
}

// InRoot opens dir as an os.Root and passes it to f.
func InRoot(dir string, f func(*os.Root) error) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	return f(root)
}
