package phone

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/haplydev/hagos/internal/config"
)

// Each update carries the complete desired settings. Token rotation, a
// pause and event changes share one revision sequence per installation.
type registration struct {
	ID       string    `json:"id"`
	Revision int64     `json:"revision"`
	Env      string    `json:"env"`
	BundleID string    `json:"bundleID"`
	Token    string    `json:"token"`
	Key      string    `json:"key"`
	Paused   time.Time `json:"paused,omitzero"`
	Events   []string  `json:"events"`
}

// This is the on-disk format. Older hubs skip entries with unknown fields
// so they can't ignore new delivery restrictions. Plan for rollback when
// adding a field, including whether it can be omitted for existing phones.
type device struct {
	registration
	Updated    time.Time `json:"updated"`
	Suspended  bool      `json:"suspended,omitempty"`
	RetryAfter time.Time `json:"retryAfter,omitzero"`
}

type devices struct {
	// A nil device blocks delayed registrations even when the phone
	// removed the ID before its first request arrived.
	known   map[string]*device
	unknown map[string]json.RawMessage
}

var (
	registrationID = regexp.MustCompile(`^[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}$`)
	errRetired     = errors.New("turn notifications off and back on to register this device again")
	errStale       = errors.New("a newer registration is already active")
)

func (r registration) valid() bool {
	if !registrationID.MatchString(r.ID) || r.Revision < 1 || len(r.Token) == 0 || len(r.Token) > 1024 ||
		!bundleID.MatchString(r.BundleID) || len(r.BundleID) > 255 || r.Events == nil || len(r.Events) > 4 {
		return false
	}
	if _, err := apnsPath(r.Env); err != nil {
		return false
	}
	if _, err := hex.DecodeString(r.Token); err != nil {
		return false
	}
	key, err := unb64(r.Key)
	if err != nil || len(key) != 32 || b64(key) != r.Key {
		return false
	}
	for i, event := range r.Events {
		switch event {
		case "blocked", "done", "review", "other":
		default:
			return false
		}
		if slices.Contains(r.Events[:i], event) {
			return false
		}
	}
	return true
}

func devicesPath() string { return filepath.Join(config.StateDir(), "apns.json") }

// A newer hub may have stored an event or a field we don't understand.
// Skip just that registration and preserve it on writes for other phones.
// A broken top-level file must never be overwritten.
func readDevices() (devices, error) {
	data, err := os.ReadFile(devicesPath())
	if errors.Is(err, os.ErrNotExist) {
		return devices{known: make(map[string]*device), unknown: make(map[string]json.RawMessage)}, nil
	}
	if err != nil {
		return devices{}, err
	}
	var raw map[string]json.RawMessage
	if json.Unmarshal(data, &raw) != nil || raw == nil {
		return devices{}, errors.New("invalid apns.json, restore the file before registering a phone")
	}
	known := make(map[string]*device, len(raw))
	for id, entry := range raw {
		var d *device
		dec := json.NewDecoder(bytes.NewReader(entry))
		dec.DisallowUnknownFields()
		if !registrationID.MatchString(id) || dec.Decode(&d) != nil || d != nil && (id != d.ID || !d.valid() || d.Updated.IsZero()) {
			continue
		}
		known[id] = d
		delete(raw, id)
	}
	return devices{known: known, unknown: raw}, nil
}

func loadDevices() (map[string]*device, error) {
	all, err := readDevices()
	return all.known, err
}

// CheckAPNSDevices reports incompatible registrations without disclosing
// device IDs, tokens or keys. Healthy devices keep receiving alerts.
func CheckAPNSDevices() error {
	all, err := readDevices()
	if err != nil {
		return err
	}
	if len(all.unknown) > 0 {
		return fmt.Errorf("skipping %s in apns.json", config.Plural(len(all.unknown), "unreadable registration"))
	}
	return nil
}

// The watch service and short-lived commands can update the same file.
// Readers see a complete snapshot and never hold the lock while sending.
func editDevices(edit func(devices) error) error {
	if err := os.MkdirAll(config.StateDir(), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(devicesPath()+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	deadline := time.Now().Add(2 * time.Second)
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) || time.Now().After(deadline) {
			return err
		}
		time.Sleep(10 * time.Millisecond)
	}
	all, err := readDevices()
	if err != nil {
		return err
	}
	if err := edit(all); err != nil {
		return err
	}
	raw := all.unknown
	for id, d := range all.known {
		entry, err := json.Marshal(d)
		if err != nil {
			return err
		}
		raw[id] = entry
	}
	data, err := json.Marshal(raw)
	if err != nil {
		return err
	}
	return config.WriteFileAtomic(devicesPath(), data, 0o600)
}

func (all devices) register(r registration, now time.Time) error {
	// We cannot compare the revision or key of an unreadable record.
	if _, unknown := all.unknown[r.ID]; unknown {
		return errStale
	}
	if old, ok := all.known[r.ID]; ok {
		if old == nil {
			return errRetired
		}
		if r.Revision < old.Revision || old.Key != r.Key {
			return errStale
		}
		if r.Revision == old.Revision {
			if old.Token != r.Token || old.Env != r.Env || old.BundleID != r.BundleID ||
				!old.Paused.Equal(r.Paused) || !slices.Equal(old.Events, r.Events) {
				return errStale
			}
			return nil
		}
	}
	d := &device{registration: r, Updated: now}
	for id, old := range all.known {
		if old != nil && r.sameDestination(old.Token, old.Env, old.BundleID) {
			d.RetryAfter = old.RetryAfter
			all.known[id] = nil
		}
	}
	// A replacement must also retire an older ID after a downgrade.
	// Read just the destination so a future field cannot prevent a match.
	for id, entry := range all.unknown {
		var old struct{ ID, Token, Env, BundleID string }
		if registrationID.MatchString(id) && json.Unmarshal(entry, &old) == nil && old.ID == id &&
			r.sameDestination(old.Token, old.Env, old.BundleID) {
			all.known[id] = nil
		}
	}
	all.known[r.ID] = d
	return nil
}

func (r registration) sameDestination(token, env, bundleID string) bool {
	return r.Env == env && r.BundleID == bundleID && strings.EqualFold(r.Token, token)
}

func apnsRequest(w http.ResponseWriter, r *http.Request, body any) bool {
	// Only native requests. A plugin running on this same origin must
	// never be able to subscribe another device through a browser POST.
	if len(r.Header.Values("Origin")) != 0 || len(r.Header.Values("Sec-Fetch-Site")) != 0 {
		http.Error(w, "use the native app", http.StatusForbidden)
		return false
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192))
	dec.DisallowUnknownFields()
	if dec.Decode(body) != nil || dec.Decode(new(any)) != io.EOF {
		http.Error(w, "invalid registration", http.StatusBadRequest)
		return false
	}
	return true
}

func changeDevice(w http.ResponseWriter, edit func(devices) error) {
	err := editDevices(edit)
	switch {
	case errors.Is(err, errRetired), errors.Is(err, errStale):
		http.Error(w, err.Error(), http.StatusConflict)
	case err != nil:
		fmt.Fprintln(os.Stderr, "APNs:", err)
		http.Error(w, "could not save notifications, check the hub's watch log", http.StatusInternalServerError)
	default:
		writeJSON(w, map[string]bool{"ok": true})
	}
}

func registerDevice(w http.ResponseWriter, r *http.Request) {
	var sub registration
	if !apnsRequest(w, r, &sub) {
		return
	}
	if !sub.valid() {
		http.Error(w, "invalid registration", http.StatusBadRequest)
		return
	}
	if APNSTopics(nil)[sub.Env] != sub.BundleID {
		http.Error(w, "configure this app and environment on the hub", http.StatusUnprocessableEntity)
		return
	}
	token, _ := hex.DecodeString(sub.Token)
	sub.Token = hex.EncodeToString(token)
	changeDevice(w, func(all devices) error { return all.register(sub, time.Now()) })
}

func removeDevice(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID string `json:"id"`
	}
	if !apnsRequest(w, r, &body) {
		return
	}
	if !registrationID.MatchString(body.ID) {
		http.Error(w, "invalid registration ID", http.StatusBadRequest)
		return
	}
	changeDevice(w, func(all devices) error { all.known[body.ID] = nil; return nil })
}
