package fleet

import (
	"crypto/rand"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/haplydev/hagos/internal/config"
)

// Pools: machines the hub's watch service makes when queued work finds no
// room, and deletes when they are idle ([pools.<name>] in its config). The
// hub runs your create and destroy commands; it knows no cloud. A machine it
// makes joins with a one-use invite like any other member, and the invite
// ties the member to the machine: its name in the fleet may differ from the
// name create got (box-2), but the invite is its own.
//
// The hub keeps what it made in fleet/pools.json, so a watch service that
// starts again still deletes what it made before.

// PoolMachine is a machine a pool made, or is making.
type PoolMachine struct {
	Pool    string    `json:"pool"`
	Name    string    `json:"name"`             // HAGOS_NAME: what create and destroy got
	Invite  string    `json:"invite"`           // the ID of its one-use invite
	Created time.Time `json:"created"`          // when create ran
	Member  string    `json:"member,omitempty"` // its name in the fleet, once it joined
	Ready   bool      `json:"ready,omitempty"`  // the watch has seen it online with its room
	Gone    string    `json:"gone,omitempty"`   // why it is deleted; set: destroy runs, or failed and runs again
	Tries   int       `json:"tries,omitempty"`  // destroys that failed
	Last    time.Time `json:"last,omitzero"`    // when destroy failed last
	Test    bool      `json:"test,omitempty"`   // made by a self-test (hagos machine test)
	Tested  bool      `json:"tested,omitempty"` // the self-test's checks ran: it goes as soon as it is idle

	// The pool's destroy, idle and boot when create ran: a pool taken out
	// of the config still deletes its machines once they are idle.
	Destroy string `json:"destroy,omitempty"`
	Idle    string `json:"idle,omitempty"`
	Boot    string `json:"boot,omitempty"`
}

// PoolTest is a pool's last self-test (hagos machine test, or a pool's
// test times): the watch service makes a machine with the pool, checks it,
// and deletes it.
type PoolTest struct {
	Requested time.Time `json:"requested,omitzero"` // when it was asked for
	Started   time.Time `json:"started,omitzero"`   // when the watch ran create
	Machine   string    `json:"machine,omitempty"`  // the machine it made
	Done      time.Time `json:"done,omitzero"`
	OK        bool      `json:"ok,omitempty"`
	Skipped   bool      `json:"skipped,omitempty"` // it did not run: the pool had no room for a test machine
	Steps     []string  `json:"steps,omitempty"`   // what happened, in order
}

// Running tells whether the test is asked for or runs, and is not done.
func (t PoolTest) Running() bool { return !t.Requested.IsZero() && t.Done.IsZero() }

func poolTestsPath() string { return filepath.Join(config.StateDir(), "fleet", "pool-tests.json") }

// PoolTests are the pools' last self-tests, by pool.
func PoolTests() map[string]PoolTest {
	tests := map[string]PoolTest{}
	if data, err := os.ReadFile(poolTestsPath()); err == nil {
		_ = json.Unmarshal(data, &tests)
	}
	return tests
}

// UpdatePoolTests changes the self-tests under the members lock. Do not
// call it from UpdatePoolMachines' f: that holds the lock.
func UpdatePoolTests(f func(map[string]PoolTest)) error {
	unlock, err := lockMembers()
	if err != nil {
		return err
	}
	defer unlock()
	tests := PoolTests()
	before, _ := json.Marshal(tests)
	f(tests)
	after, err := json.Marshal(tests)
	if err != nil || string(before) == string(after) {
		return err // the watch looks every 30 seconds: no write when nothing changed
	}
	if err := os.MkdirAll(filepath.Dir(poolTestsPath()), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(tests, "", "  ")
	if err != nil {
		return err
	}
	return config.WriteFileAtomic(poolTestsPath(), append(data, '\n'), 0o600)
}

func poolsPath() string { return filepath.Join(config.StateDir(), "fleet", "pools.json") }

// PoolMachines lists what the pools made and have not deleted yet.
func PoolMachines() []PoolMachine {
	var list []PoolMachine
	if data, err := os.ReadFile(poolsPath()); err == nil {
		_ = json.Unmarshal(data, &list)
	}
	return list
}

// UpdatePoolMachines changes the list in one go: f gets it as it is, and
// what f gives back is saved. It holds the members' lock, so joins and the
// pool runner see each other's changes whole.
func UpdatePoolMachines(f func([]PoolMachine) []PoolMachine) error {
	unlock, err := lockMembers()
	if err != nil {
		return err
	}
	defer unlock()
	list := f(PoolMachines())
	if len(list) == 0 {
		if err := os.Remove(poolsPath()); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	data, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	return config.WriteFileAtomic(poolsPath(), append(data, '\n'), 0o600)
}

// PoolMachineName is a new name for a machine of pool: the pool's name and
// a few random letters, so a machine made again never has an old one's name
// (its old host key, its old wip refs).
func PoolMachineName(pool string) string {
	const letters = "abcdefghijklmnopqrstuvwxyz0123456789"
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	for i := range b {
		b[i] = letters[int(b[i])%len(letters)]
	}
	return pool + "-" + string(b)
}

// MemberOf finds the member that joined with the invite called invite.
func MemberOf(members []Member, invite string) (Member, bool) {
	i := slices.IndexFunc(members, func(m Member) bool { return invite != "" && m.Invite == invite })
	if i < 0 {
		return Member{}, false
	}
	return members[i], true
}

// RevokeInvite drops the invite called id, if it is still there.
func RevokeInvite(id string) {
	if id != "" && !strings.EqualFold(id, "all") {
		_, _ = RevokeInvites(id)
	}
}
