package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/fleet"
)

// Join brings the setup: what the hub serves its members, and how a member
// takes it. See internal/fleet/setup.go.

// hubSetupTick is how often a member asks its hub for the setup.
const hubSetupTick = 3 * time.Minute

// setupCache keeps each member's setup for a minute: members ask every few
// minutes, and a setup reads the config, git and the keychain. An entry is
// for the member as it is saved, not for its name: a name comes free when a
// member is forgotten, and a new machine with it (or the same one with
// another invite: another account, other repos, tokens or not) must not get
// the setup, tokens and all, made for the one before.
type setupCache struct {
	mu    sync.Mutex
	build func(fleet.Member) (fleet.Setup, error)
	byKey map[string]cachedSetup
}

type cachedSetup struct {
	s  fleet.Setup
	at time.Time
}

const setupCacheFor = time.Minute

func newSetupCache(build func(fleet.Member) (fleet.Setup, error)) *setupCache {
	return &setupCache{build: build, byKey: map[string]cachedSetup{}}
}

// get gives m's setup, from the cache when it was made for m as it is now.
func (c *setupCache) get(m fleet.Member) (fleet.Setup, error) {
	data, err := json.Marshal(m) // every field: ID, invite, account, repos, tokens, when it joined
	if err != nil {
		return fleet.Setup{}, err
	}
	key := string(data)
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	for k, e := range c.byKey {
		if now.Sub(e.at) >= setupCacheFor {
			delete(c.byKey, k)
		}
	}
	if e, ok := c.byKey[key]; ok {
		return e.s, nil
	}
	s, err := c.build(m)
	if err == nil {
		c.byKey[key] = cachedSetup{s, now}
	}
	return s, err
}

func (a *app) setupDeps() fleet.SetupDeps {
	cache := newSetupCache((&app{o: a.o, cfg: a.cfg, h: a.h}).setupFor)
	return fleet.SetupDeps{
		Setup: cache.get,
		Binary: func(goos, goarch string) (string, string, error) {
			path, err := binaryFor(goos, goarch)
			return path, version, err
		},
	}
}

// setupFor is the setup this hub gives member m: what machine sync gives a
// machine. Tokens only go out when m's invite carried them (the API leaves
// them out otherwise).
func (a *app) setupFor(m fleet.Member) (fleet.Setup, error) {
	var s fleet.Setup
	mach := m.Machine()
	// A hub without a config.toml gives none, as machine sync does.
	if text, err := a.hubConfigFor(mach); err == nil {
		s.Config = text
	} else if !errors.Is(err, fs.ErrNotExist) {
		return s, err
	}
	id := identityFor(mach)
	id.TailscaleID = "" // it joined: it has the hub already, with its address
	var err error
	if s.Identity, err = json.Marshal(id); err != nil {
		return s, err
	}
	if m.Tokens && m.Account != "" {
		s.Tokens = loadTokens(m.Account)
	}
	return s, nil
}

// configBody is a hub.toml without the stamp at its top, which has the time
// it was made: what tells whether the config changed.
func configBody(text string) string {
	if strings.HasPrefix(text, hubStamp) {
		if _, body, ok := strings.Cut(text, "\n\n"); ok {
			return body
		}
	}
	return text
}

// applySetup takes the setup a hub gave this member. At join it takes all
// of it; later only what changed. It tells whether a new build of Hagos
// is in place.
func applySetup(ctx context.Context, hub fleet.Hub, s fleet.Setup, atJoin bool) (bool, error) {
	if s.Config != "" {
		path := filepath.Join(config.ConfigHome(), config.HubConfigFile)
		cur, _ := os.ReadFile(path)
		if configBody(string(cur)) != configBody(s.Config) {
			if err := writeHubConfig([]byte(s.Config)); err != nil {
				return false, err
			}
			fmt.Printf("%s  the config of %s → %s\n", time.Now().Format("15:04:05"), hub.Name, config.Tilde(path))
		}
	}
	// The tokens it gives are all it gives: none when its invite carries
	// none, so the ones of an account before go again.
	if _, err := takeHubSecrets("join:"+hub.ID, s.Tokens); err != nil {
		return false, err
	}
	if atJoin && len(s.Identity) > 0 {
		var id hubIdentity
		if err := json.Unmarshal(s.Identity, &id); err != nil {
			return false, fmt.Errorf("the hub's setup: %w", err)
		}
		id.TailscaleID = ""
		if err := applyIdentity(id); err != nil {
			return false, err
		}
	}
	return takeBuild(ctx, hub, s)
}

// takeBuild puts the hub's build of Hagos in place of this one, when it
// is another and not older. A build is told by its sha256, so a hub whose
// version string and file do not match cannot make members fetch forever.
func takeBuild(ctx context.Context, hub fleet.Hub, s fleet.Setup) (bool, error) {
	if s.SHA256 == "" || fleet.OlderBuild(s.Version, version) {
		return false, nil
	}
	self, err := selfPath()
	if err != nil {
		return false, err
	}
	if cur, err := fleet.FileSHA256(self); err != nil || cur == s.SHA256 {
		return false, err
	}
	if err := fleet.FetchBinaryWithToken(ctx, hub.Addr, hub.Token, runtime.GOOS, runtime.GOARCH, s.SHA256, self); err != nil {
		return false, fmt.Errorf("the build of %s: %w", hub.Name, err)
	}
	fmt.Printf("%s  Hagos %s from %s → %s\n", time.Now().Format("15:04:05"), s.Version, hub.Name, config.Tilde(self))
	return true, nil
}

// selfPath is where this Hagos is; tests point it elsewhere.
var selfPath = func() (string, error) {
	self, err := os.Executable()
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(self); err == nil {
		self = resolved
	}
	return self, nil
}

// joinedHubs are the hubs this machine joined (node join), not those that
// added it.
func joinedHubs() []fleet.Hub {
	var out []fleet.Hub
	for _, h := range fleet.LoadHubs() {
		if h.Addr != "" {
			out = append(out, h)
		}
	}
	return out
}

// hubSync asks the hubs this machine joined for their setup, takes what
// changed, and starts the watch again with a new build. It says what went
// wrong only when that changes, as a hub that sleeps (a laptop) does not
// answer for hours.
type hubSync struct {
	lastErr map[string]string
}

func (h *hubSync) tick() {
	if h.lastErr == nil {
		h.lastErr = map[string]string{}
	}
	newBuild := false
	for _, hub := range joinedHubs() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		s, err := fleet.FetchSetupWithToken(ctx, hub.Addr, hub.Token, runtime.GOOS, runtime.GOARCH)
		if err == nil {
			var nb bool
			nb, err = applySetup(ctx, hub, s, false)
			newBuild = newBuild || nb
		}
		cancel()
		msg := ""
		if err != nil {
			msg = err.Error()
		}
		if msg != h.lastErr[hub.ID] && msg != "" {
			fmt.Printf("%s  setup from %s: %s\n", time.Now().Format("15:04:05"), hub.Name, msg)
		}
		h.lastErr[hub.ID] = msg
	}
	if newBuild {
		restartWatch()
	}
}

// restartWanted is set when the watch should start again with a new build
// once it has stopped.
var restartWanted atomic.Bool

// restartWatch stops the watch as a signal would, so its plugins, ssh
// connections and work in progress stop as they should; then the watch
// runs the new build in this process (execSelf).
func restartWatch() {
	fmt.Printf("%s  starting again with the new build\n", time.Now().Format("15:04:05"))
	restartWanted.Store(true)
	if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
		fmt.Printf("%s  ! cannot stop to start the new build: %v\n", time.Now().Format("15:04:05"), err)
	}
}

// execSelf runs this process again with the binary now at its path: the
// same process ID, so the service manager sees nothing. Agents run under
// the Herdr server, which is not this process, and keep running.
func execSelf() {
	self, err := selfPath()
	if err == nil {
		err = syscall.Exec(self, os.Args, os.Environ())
	}
	fmt.Printf("%s  ! cannot start the new build: %v\n", time.Now().Format("15:04:05"), err)
}
