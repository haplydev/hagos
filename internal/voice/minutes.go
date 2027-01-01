package voice

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/haplydev/hagos/internal/config"
)

// minutes counts how long you talked this month, for monthly_minutes. Only
// the watch service writes the file, and a new month starts it again, so it
// stays one line.
type minutes struct {
	mu  sync.Mutex
	now func() time.Time // tests replace it
}

type month struct {
	Month   string  `json:"month"` // 2027-01, on this machine's clock
	Seconds float64 `json:"seconds"`
}

func minutesFile() string { return filepath.Join(config.StateDir(), "voice-minutes.json") }

// read is this month's count. A file that cannot be read is an error, not
// zero: else a broken file would take the limit away.
func (m *minutes) read() (month, error) {
	cur := month{Month: m.now().Format("2006-01")}
	data, err := os.ReadFile(minutesFile())
	if errors.Is(err, fs.ErrNotExist) {
		return cur, nil
	}
	if err != nil {
		return cur, err
	}

	var saved month
	if err := json.Unmarshal(data, &saved); err != nil || saved.Seconds < 0 {
		return cur, fmt.Errorf("cannot read how long you talked this month in %s; remove the file to start from zero", config.Tilde(minutesFile()))
	}
	if saved.Month == cur.Month {
		return saved, nil
	}
	return cur, nil
}

func (m *minutes) add(d time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	cur, err := m.read()
	if err != nil {
		return err
	}
	cur.Seconds += d.Seconds()
	data, err := json.Marshal(cur)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(config.StateDir(), 0o700); err != nil {
		return err
	}
	return config.WriteFileAtomic(minutesFile(), append(data, '\n'), 0o600)
}

func (m *minutes) used() (time.Duration, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	cur, err := m.read()
	return time.Duration(cur.Seconds * float64(time.Second)), err
}

// UsedThisMonth is how long you talked this month.
func UsedThisMonth() (time.Duration, error) {
	return (&minutes{now: time.Now}).used()
}
