package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// HomeLockFile is the file in ConfigHome that LockHome locks.
const HomeLockFile = ".lock"

// lockWait is how long LockHome waits for another change to end.
var lockWait = 10 * time.Second

// LockHome lets one change of the home config (config.toml, the repo files
// and the loop templates) run at a time, also across processes: the phone
// app in the watch service, and hagos loop add or hagos config init in a
// terminal. Hold it from reading the file to writing it, and to putting
// it back. It waits up to 10 seconds for another change to end. Not
// reentrant: one change takes it once.
func LockHome() (unlock func(), err error) {
	if err := os.MkdirAll(ConfigHome(), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(ConfigHome(), HomeLockFile), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(lockWait)
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() {
				_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
				f.Close()
			}, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			f.Close()
			return nil, err
		}
		if time.Now().After(deadline) {
			f.Close()
			return nil, fmt.Errorf("another hagos is changing the config in %s: try again", Tilde(ConfigHome()))
		}
		time.Sleep(50 * time.Millisecond)
	}
}
