package fleet

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/haplydev/hagos/internal/config"
)

// Members: machines that joined this hub by themselves, with an invite
// (hagos machine invite here, hagos node join there). Nobody adds them
// by hand and they have no [machines.<label>] section, so any number of them
// can come and go: VMs made from one image, short-lived cloud environments.
// The hub keeps one small file per member and forgets a member that has been
// away longer than its invite allows. See docs/fleet-scale-plan.md.
//
// POST /v1/join    a machine with an invite becomes a member (again: no change)
// POST /v1/leave   a member takes itself out
//
// Both are served by the hub's watch service, next to the node API, to any
// node on the tailnet: the invite is what lets a machine in, and tailscale
// whois says which machine it is.

// Invite lets machines join this hub. Only the hash of its token is kept.
type Invite struct {
	ID         string    `json:"id"`   // the first characters of Hash: what list and revoke use
	Hash       string    `json:"hash"` // sha256 of the token
	Group      string    `json:"group,omitempty"`
	Account    string    `json:"account,omitempty"`
	MaxAgents  int       `json:"max_agents,omitempty"`
	MaxWorking int       `json:"max_working,omitempty"`
	MaxLoad    *float64  `json:"max_load,omitempty"` // nil: the default
	Repos      []string  `json:"repos,omitempty"`
	Uses       int       `json:"uses"`             // how many machines may still join; -1: no limit
	Forget     int       `json:"forget_seconds"`   // forget a member that was away this long; 0: never
	Tokens     bool      `json:"tokens,omitempty"` // its members get the tokens of Account from the hub
	Pool       string    `json:"pool,omitempty"`   // a pool made it for one of its machines (pools.go)
	Created    time.Time `json:"created"`
	Expires    time.Time `json:"expires"`
}

// Member is a machine that joined.
type Member struct {
	Name       string    `json:"name"`
	ID         string    `json:"id"`                     // tailscale's stable node ID
	Node       string    `json:"node,omitempty"`         // its name on the tailnet
	Target     string    `json:"target"`                 // ssh target: user@tailnet-ip
	Saved      string    `json:"herdr_target,omitempty"` // the target the hub saved in Herdr for it
	API        string    `json:"api"`                    // its node API: tailnet-ip:port
	Version    string    `json:"version,omitempty"`
	Invite     string    `json:"invite,omitempty"` // the ID of the invite it came in with
	Group      string    `json:"group,omitempty"`
	Account    string    `json:"account,omitempty"`
	MaxAgents  int       `json:"max_agents,omitempty"`
	MaxWorking int       `json:"max_working,omitempty"`
	MaxLoad    *float64  `json:"max_load,omitempty"` // nil: the default
	Repos      []string  `json:"repos,omitempty"`
	Forget     int       `json:"forget_seconds"`
	Tokens     bool      `json:"tokens,omitempty"` // it gets the tokens of Account from the hub
	Pool       string    `json:"pool,omitempty"`   // a pool made it: the hub deletes it when it is idle
	Tunnel     bool      `json:"tunnel,omitempty"` // the hub cannot reach it: it connects to /v1/tunnel
	TokenHash  string    `json:"token_hash,omitempty"`
	Joined     time.Time `json:"joined"`
	Seen       time.Time `json:"seen"` // when it joined last (a machine may join on every boot)
}

// Machine is m as the rest of the fleet code knows machines.
func (m Member) Machine() Machine {
	return Machine{Name: m.Name, Target: m.Target, Member: true, NodeID: m.ID, Pool: m.Pool, Tunnel: m.Tunnel, Cfg: config.MachineConfig{
		Group: m.Group, Account: m.Account, MaxAgents: m.MaxAgents, MaxWorking: m.MaxWorking, MaxLoad: m.MaxLoad, Repos: m.Repos, Target: m.Target,
	}}
}

func invitesPath() string { return filepath.Join(config.StateDir(), "fleet", "invites.json") }
func membersDir() string  { return filepath.Join(config.StateDir(), "fleet", "members") }
func memberPath(name string) string {
	return filepath.Join(membersDir(), name+".json")
}

// lockMembers is held while invites or the set of members change, so two
// joins at once cannot take the same name or the last use of an invite.
func lockMembers() (func(), error) {
	dir := filepath.Join(config.StateDir(), "fleet")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	return lockFile(filepath.Join(dir, "members.lock"))
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(token)))
	return hex.EncodeToString(sum[:])
}

// loadInvites reads the invites that still count: not expired, uses left.
func loadInvites(now time.Time) []Invite {
	var all []Invite
	if data, err := os.ReadFile(invitesPath()); err == nil {
		_ = json.Unmarshal(data, &all)
	}
	return slices.DeleteFunc(all, func(in Invite) bool { return !now.Before(in.Expires) || in.Uses == 0 })
}

func saveInvites(list []Invite) error {
	if len(list) == 0 {
		if err := os.Remove(invitesPath()); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	data, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	return config.WriteFileAtomic(invitesPath(), append(data, '\n'), 0o600)
}

// Invites lists the invites machines can still join with.
func Invites() []Invite { return loadInvites(time.Now()) }

// NewInvite stores in and returns the token for it. The token is shown
// once: only its hash is kept.
func NewInvite(in Invite, ttl time.Duration) (token string, saved Invite, err error) {
	if ttl <= 0 {
		return "", in, errors.New("an invite needs a time limit")
	}
	if in.Uses == 0 || in.Uses < -1 {
		return "", in, errors.New("an invite needs at least one use")
	}
	raw := make([]byte, 20)
	if _, err := rand.Read(raw); err != nil {
		return "", in, err
	}
	token = strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(raw))
	in.Hash = hashToken(token)
	in.ID = in.Hash[:8]
	in.Created = time.Now()
	in.Expires = in.Created.Add(ttl)
	unlock, err := lockMembers()
	if err != nil {
		return "", in, err
	}
	defer unlock()
	if err := saveInvites(append(loadInvites(in.Created), in)); err != nil {
		return "", in, err
	}
	return token, in, nil
}

// RevokeInvites drops the invite called id ("all": every one) and tells how
// many went. Machines that already joined stay.
func RevokeInvites(id string) (int, error) {
	unlock, err := lockMembers()
	if err != nil {
		return 0, err
	}
	defer unlock()
	list := loadInvites(time.Now())
	keep := slices.DeleteFunc(slices.Clone(list), func(in Invite) bool { return id == "all" || in.ID == id })
	if len(keep) == len(list) {
		return 0, nil
	}
	return len(list) - len(keep), saveInvites(keep)
}

// Members lists the machines that joined this hub, by name.
func Members() []Member {
	entries, err := os.ReadDir(membersDir())
	if err != nil {
		return nil
	}
	var out []Member
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(membersDir(), e.Name()))
		if err != nil {
			continue
		}
		var m Member
		if json.Unmarshal(data, &m) == nil && m.Name != "" && m.Name+".json" == e.Name() {
			out = append(out, m)
		}
	}
	slices.SortFunc(out, func(a, b Member) int { return strings.Compare(a.Name, b.Name) })
	return out
}

func saveMember(m Member) error {
	if err := os.MkdirAll(membersDir(), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return config.WriteFileAtomic(memberPath(m.Name), append(data, '\n'), 0o600)
}

// forgetMember removes what the hub keeps of a member; callers hold the lock.
func forgetMember(name string) error {
	var gone Member
	for _, m := range Members() {
		if m.Name == name {
			gone = m
		}
	}
	if err := os.Remove(memberPath(name)); err != nil && !os.IsNotExist(err) {
		return err
	}
	_ = os.Remove(RowsCachePath(name))
	_ = os.Remove(apiStatePath(name))
	if gone.Target != "" {
		dropHerdrMachine(name, config.FirstNonEmpty(gone.Saved, gone.Target))
		dropHostKeys(gone)
	}
	return nil
}

// --- host keys of members ---

// MembersKnownHosts is where Hagos keeps the ssh host keys of members,
// by node ID (HostKeyAlias): a new machine at an old one's tailnet address
// never meets the old key, and short-lived machines do not fill your
// ~/.ssh/known_hosts.
func MembersKnownHosts() string { return filepath.Join(config.StateDir(), "fleet", "known_hosts") }

// hostKeyAlias is the name a member's host key is kept under. ssh writes
// host names in lower case, so it is lower case already.
func hostKeyAlias(nodeID string) string { return "hagos-node-" + strings.ToLower(nodeID) }

// dropHostKeys forgets the host keys of a member that is gone: Hagos',
// and the one in ~/.ssh/known_hosts for its address, which Herdr's ssh and
// yours use (a new machine may get that address).
func dropHostKeys(m Member) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if m.ID != "" {
		if _, err := os.Stat(MembersKnownHosts()); err == nil {
			_ = runTool(ctx, "ssh-keygen", "-R", hostKeyAlias(m.ID), "-f", MembersKnownHosts())
		}
	}
	dropKnownHost(ctx, m.Target)
	if m.Saved != m.Target {
		dropKnownHost(ctx, m.Saved)
	}
}

// dropKnownHost removes target's address from ~/.ssh/known_hosts, where
// the hub's ssh for Herdr put it (SaveHerdrMachine).
func dropKnownHost(ctx context.Context, target string) {
	host, _ := SSHHost(target)
	host = host[strings.LastIndex(host, "@")+1:]
	home, _ := os.UserHomeDir()
	if known := filepath.Join(home, ".ssh", "known_hosts"); host != "" && home != "" {
		if _, err := os.Stat(known); err == nil {
			_ = runTool(ctx, "ssh-keygen", "-R", host, "-f", known)
		}
	}
}

// --- the member in the hub's Herdr ---

// A member is a Herdr machine on the hub too, so Herdr's sidebar shows its
// workspaces and you can go there. The hub saves it when the member joins
// and removes it when the member is forgotten or removed. A Herdr machine
// you saved yourself under that name, for another target, is left alone;
// one the hub saved for an old target (the member joined again as another
// user or from another address) is replaced.

// runTool runs herdr or ssh-keygen for the hub's notes of its members.
// Tests replace it; while they fake herdr's machine list
// (HAGOS_MACHINES), the real tools never run.
var runTool = func(ctx context.Context, name string, args ...string) error {
	if config.Getenv("HAGOS_MACHINES") != "" {
		return nil
	}
	if _, err := exec.LookPath(name); err != nil {
		return nil
	}
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s %s: %v: %s", name, strings.Join(args, " "), err, config.LastLine(strings.TrimSpace(string(out))))
	}
	return nil
}

// SaveHerdrMachine saves the member called name as a Herdr machine here,
// unless Herdr has one by that name. Herdr is installed and its server runs
// there (the member's watch service starts it), so herdr asks nothing.
func SaveHerdrMachine(name string) error {
	var m Member
	for _, mm := range Members() {
		if mm.Name == name {
			m = mm
		}
	}
	if m.Target == "" || !herdrHere() {
		return nil // no Herdr here: no host key to take for it either
	}
	hms, err := HerdrMachines()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	for _, hm := range hms {
		if hm.Label != m.Name {
			continue
		}
		if hm.Target == m.Target {
			return nil
		}
		if m.Saved == "" || hm.Target != m.Saved {
			return fmt.Errorf("Herdr has a machine %s for %s already, so %s (%s) is not in Herdr", hm.Label, hm.Target, m.Name, m.Target)
		}
		// The hub saved it for where the member was before: replace it.
		if err := runTool(ctx, "herdr", "machine", "remove", hm.ID); err != nil {
			return err
		}
		dropKnownHost(ctx, m.Saved)
	}
	// Herdr's ssh checks host keys strictly, and a member is new to this
	// hub's ~/.ssh/known_hosts. Take its key on first contact, as Hagos
	// does: it just showed the tailnet who it is (join). Forgetting it
	// removes the key again (dropHostKeys).
	host, port := SSHHost(m.Target)
	args := []string{"-o", "BatchMode=yes", "-o", "StrictHostKeyChecking=accept-new", "-o", "ConnectTimeout=10"}
	if port != "" {
		args = append(args, "-p", port)
	}
	if err := runTool(ctx, SSHProgram(), append(args, host, "true")...); err != nil {
		return fmt.Errorf("%s is not in Herdr: %w", m.Name, err)
	}
	if err := runTool(ctx, "herdr", "machine", "add", m.Target, "--label", m.Name); err != nil {
		return err
	}
	return noteSaved(m.Name, m.Target)
}

// herdrHere tells whether this hub has Herdr to save members in. The tests
// fake Herdr with HAGOS_MACHINES.
func herdrHere() bool {
	if config.Getenv("HAGOS_MACHINES") != "" {
		return true
	}
	_, err := exec.LookPath("herdr")
	return err == nil
}

// noteSaved writes down that the hub saved the member called name in
// Herdr for target, so it knows the entry for its own later.
func noteSaved(name, target string) error {
	unlock, err := lockMembers()
	if err != nil {
		return err
	}
	defer unlock()
	for _, m := range Members() {
		if m.Name == name && m.Saved != target {
			m.Saved = target
			return saveMember(m)
		}
	}
	return nil
}

// dropHerdrMachine removes the Herdr machine saved for a member: the one
// with its name and target.
func dropHerdrMachine(name, target string) {
	hms, _ := HerdrMachines()
	for _, hm := range hms {
		if hm.Label == name && hm.Target == target {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			if err := runTool(ctx, "herdr", "machine", "remove", hm.ID); err != nil {
				fmt.Printf("%s  %v\n", time.Now().Format("15:04:05"), err)
			}
			cancel()
		}
	}
}

// RemoveMember takes the member called name out of the fleet, and tells
// whether there was one.
func RemoveMember(name string) (bool, error) {
	unlock, err := lockMembers()
	if err != nil {
		return false, err
	}
	defer unlock()
	if _, err := os.Stat(memberPath(name)); err != nil {
		return false, nil
	}
	return true, forgetMember(name)
}

// removeMemberSeen removes the member called name unless it joined again
// since seen.
func removeMemberSeen(name string, seen time.Time) bool {
	unlock, err := lockMembers()
	if err != nil {
		return false
	}
	defer unlock()
	for _, m := range Members() {
		if m.Name == name && m.Seen.Equal(seen) {
			return forgetMember(name) == nil
		}
	}
	return false
}

// IsJoinHub tells whether this machine has invites out or members, so its
// watch service must listen for them.
func IsJoinHub() bool {
	// Invites that still count: the file stays after its last one ran out.
	if len(loadInvites(time.Now())) > 0 {
		return true
	}
	entries, _ := os.ReadDir(membersDir())
	return len(entries) > 0
}

// JoinRequest is what a machine sends to join.
type JoinRequest struct {
	Token       string `json:"token"`
	Name        string `json:"name"` // the name it would like
	User        string `json:"user"` // who to ssh in as (optional when Tunnel is true)
	Version     string `json:"version,omitempty"`
	Tunnel      bool   `json:"tunnel,omitempty"`       // hub cannot reach this machine inbound
	MemberToken string `json:"member_token,omitempty"` // existing member token when re-joining
}

// JoinAnswer is what the hub says to a machine that joined.
type JoinAnswer struct {
	Name   string `json:"name"` // its name in the fleet: what it asked for, or that with -2, -3, ...
	Hub    string `json:"hub"`  // the hub's own name
	Forget int    `json:"forget_seconds"`
	Token  string `json:"token,omitempty"` // member bearer token for tunnel and non-tailnet calls
}

// JoinError is a no to a join, with the HTTP status for it.
type JoinError struct {
	Code int
	Msg  string
}

func (e *JoinError) Error() string { return e.Msg }

// MemberName makes a name a machine asked for safe to use as a file name, in
// name@machine and on a command line.
func MemberName(name string) string {
	return config.Slugify(name, 40)
}

// loginName tells whether s can be the user of an ssh target: nothing ssh
// or a shell would read as something else.
func loginName(s string) bool {
	if s == "" || len(s) > 64 || s[0] == '-' {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-' || r == '.') {
			return false
		}
	}
	return true
}

func newRandomToken() (string, error) {
	raw := make([]byte, 20)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(raw)), nil
}

// Join makes the tailnet node caller, calling from ip, a member. taken are
// the names it cannot have (the hub's own, machines in the config, groups).
// A node that is a member already keeps its name and uses up nothing, so a
// machine can join on every boot. When req.Tunnel is true, the machine may
// join without Tailscale (caller.NodeID may be empty) and receives a member
// bearer token for /v1/tunnel, /v1/join/setup and /v1/leave.
func Join(caller Caller, ip string, req JoinRequest, taken []string, now time.Time) (JoinAnswer, error) {
	if !req.Tunnel {
		if caller.NodeID == "" || net.ParseIP(ip) == nil {
			return JoinAnswer{}, &JoinError{http.StatusForbidden, "who is calling?"}
		}
		if !loginName(req.User) {
			return JoinAnswer{}, &JoinError{http.StatusBadRequest, fmt.Sprintf("%q is not a user name to ssh in as", config.Truncate(req.User, 70))}
		}
	}
	want := MemberName(req.Name)
	if want == "" && caller.Node != "" {
		want = MemberName(strings.Split(caller.Node, ".")[0])
	}
	if want == "" {
		return JoinAnswer{}, &JoinError{http.StatusBadRequest, "join with a name (--name)"}
	}
	unlock, err := lockMembers()
	if err != nil {
		return JoinAnswer{}, err
	}
	defer unlock()
	invites := loadInvites(now)
	before := slices.Clone(invites) // to give a use back when the member is not saved
	hash := hashToken(req.Token)
	at := slices.IndexFunc(invites, func(in Invite) bool { return in.Hash == hash })
	spent := false // the join takes a use of invites[at]
	members := Members()
	var m Member
	existing := -1
	if caller.NodeID != "" {
		existing = slices.IndexFunc(members, func(o Member) bool { return o.ID == caller.NodeID })
	}
	if existing < 0 && req.MemberToken != "" {
		mh := hashToken(req.MemberToken)
		existing = slices.IndexFunc(members, func(o Member) bool { return o.TokenHash != "" && o.TokenHash == mh })
	}
	if existing >= 0 {
		// A member already. Its invite may be used up or gone by now. The
		// same invite again is a retry (a machine joins on every boot) and
		// uses up nothing; another invite that still counts is a new grant
		// (account, repos, tokens) and takes a use of it like a new machine.
		m = members[existing]
		if at >= 0 {
			spent = invites[at].ID != m.Invite
			m.setFrom(invites[at])
		}
	} else {
		if at < 0 {
			return JoinAnswer{}, &JoinError{http.StatusForbidden, "this invite is not known here, is used up, or has run out: make a new one on the hub with hagos machine invite"}
		}
		used := func(name string) bool {
			// A group of an invite too, also of this one: --on <name> means
			// the machine before the group, so the group could not be picked.
			return name == "local" || name == "any" || name == "all" || slices.Contains(taken, name) ||
				slices.ContainsFunc(invites, func(in Invite) bool { return in.Group == name }) ||
				slices.ContainsFunc(members, func(o Member) bool { return o.Name == name })
		}
		name := want
		for n := 2; used(name); n++ {
			name = want + "-" + strconv.Itoa(n)
		}
		id := caller.NodeID
		if id == "" {
			raw := make([]byte, 8)
			if _, err := rand.Read(raw); err != nil {
				return JoinAnswer{}, err
			}
			id = "tun-" + hex.EncodeToString(raw)
		}
		m = Member{Name: name, ID: id, Joined: now}
		m.setFrom(invites[at])
		spent = true
	}
	m.Node, m.Version, m.Seen = caller.Node, config.Truncate(req.Version, 60), now
	memberToken := ""
	if req.Tunnel {
		m.Tunnel = true
		m.API = ""
		// On the tailnet (userspace Tailscale, as in a Modal Sandbox), ssh
		// in still works: Tailscale SSH needs no listener of its own. Herdr
		// here and machine sync use it; the rest goes over the tunnel.
		m.Target = ""
		if caller.NodeID != "" && net.ParseIP(ip) != nil && loginName(req.User) {
			m.Target = req.User + "@" + ip
		}
		if req.MemberToken != "" && m.TokenHash == hashToken(req.MemberToken) {
			memberToken = req.MemberToken
		} else {
			tok, err := newRandomToken()
			if err != nil {
				return JoinAnswer{}, err
			}
			memberToken = tok
			m.TokenHash = hashToken(tok)
		}
	} else {
		m.Tunnel = false
		m.Target = req.User + "@" + ip
		m.API = net.JoinHostPort(ip, strconv.Itoa(APIPort))
	}
	// The use of the invite first, then the member: a member saved with
	// its use not taken would let one more machine in. When the member is
	// not saved, the use goes back; under the lock nobody else changed the
	// invites meanwhile.
	if spent && invites[at].Uses > 0 {
		invites[at].Uses--
		if err := saveInvites(slices.DeleteFunc(invites, func(in Invite) bool { return in.Uses == 0 })); err != nil {
			return JoinAnswer{}, fmt.Errorf("the invite: %w", err)
		}
		if err := saveMember(m); err != nil {
			if rerr := saveInvites(before); rerr != nil {
				return JoinAnswer{}, fmt.Errorf("%w (and the invite lost a use for nobody: %v)", err, rerr)
			}
			return JoinAnswer{}, err
		}
	} else if err := saveMember(m); err != nil {
		return JoinAnswer{}, err
	}
	if !m.Tunnel {
		SaveAPIAddr(m.Name, m.API)
	}
	return JoinAnswer{Name: m.Name, Hub: LocalName(), Forget: m.Forget, Token: memberToken}, nil
}

func (m *Member) setFrom(in Invite) {
	m.Invite, m.Group, m.Account, m.MaxAgents, m.MaxWorking, m.MaxLoad, m.Repos, m.Forget, m.Tokens, m.Pool =
		in.ID, in.Group, in.Account, in.MaxAgents, in.MaxWorking, in.MaxLoad, in.Repos, in.Forget, in.Tokens, in.Pool
}

// Leave takes the member that is tailnet node id out, and gives its name
// ("" when it was no member).
func Leave(id string) (string, error) {
	unlock, err := lockMembers()
	if err != nil {
		return "", err
	}
	defer unlock()
	for _, m := range Members() {
		if m.ID == id && id != "" {
			return m.Name, forgetMember(m.Name)
		}
	}
	return "", nil
}

// --- the hub's side of join, in its watch service ---

// isJoinPath tells whether path is for machines that are not hubs of this
// one: the invite lets them in, not hubs.json.
func isJoinPath(path string) bool {
	return path == "/v1/join" || path == "/v1/leave" || strings.HasPrefix(path, "/v1/join/")
}

func (s *APIServer) handleJoin(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	var req JoinRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, `send {"token", "name", "user"}`, http.StatusBadRequest)
		return
	}
	if req.MemberToken == "" {
		if tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
			req.MemberToken = strings.TrimSpace(tok)
		}
	}
	var caller Caller
	var err error
	if isTailnetHost(r.Host) {
		caller, err = s.caller(r.Context(), r.RemoteAddr)
	}
	if !req.Tunnel {
		if !isTailnetHost(r.Host) {
			refuse(w, "forbidden", http.StatusForbidden)
			return
		}
		if err != nil {
			http.Error(w, "who is calling? "+err.Error(), http.StatusForbidden)
			return
		}
	}
	ip, _, _ := net.SplitHostPort(r.RemoteAddr)
	var taken []string
	if s.deps.Taken != nil {
		taken = s.deps.Taken()
	}
	ans, err := Join(caller, ip, req, taken, time.Now())
	if je := (*JoinError)(nil); errors.As(err, &je) {
		http.Error(w, je.Msg, je.Code)
		return
	}
	if err != nil {
		http.Error(w, "could not keep the member: "+err.Error(), http.StatusInternalServerError)
		return
	}
	via := config.FirstNonEmpty(caller.Node, caller.NodeID)
	if req.Tunnel {
		if via != "" {
			via += ", tunnel"
		} else {
			via = "tunnel"
		}
	}
	fmt.Printf("%s  %s joined (%s)\n", time.Now().Format("15:04:05"), ans.Name, via)
	writeAPIJSON(w, ans)
	// After the answer: herdr reaches the member over ssh, which takes a
	// moment, and the member waits for nothing of it. A tunneled machine
	// off the tailnet has no ssh target, and SaveHerdrMachine skips it.
	go func() {
		if err := SaveHerdrMachine(ans.Name); err != nil {
			fmt.Printf("%s  %v\n", time.Now().Format("15:04:05"), err)
		}
	}()
}

func (s *APIServer) handleLeave(w http.ResponseWriter, r *http.Request) {
	m, ok := s.memberCalling(r)
	if !ok {
		// Fall back to tailscale whois error message for non-members on tailnet
		if _, err := s.caller(r.Context(), r.RemoteAddr); err != nil {
			http.Error(w, "who is calling? "+err.Error(), http.StatusForbidden)
			return
		}
		writeAPIJSON(w, map[string]string{"name": ""})
		return
	}
	name, err := Leave(m.ID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if name != "" {
		fmt.Printf("%s  %s left\n", time.Now().Format("15:04:05"), name)
	}
	writeAPIJSON(w, map[string]string{"name": name})
}

// --- the machine's side of join ---

// HubAddr reads where a hub is: host or host:port, with the node API's port
// when none is given.
func HubAddr(s string) (host, port string, err error) {
	s = strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(s), "http://"), "/")
	if s == "" || strings.ContainsAny(s, "/ \t") {
		return "", "", fmt.Errorf("%q is not a hub address (its tailnet name or address, as hagos machine invite printed it)", s)
	}
	if h, p, err := net.SplitHostPort(s); err == nil {
		return h, p, nil
	}
	return strings.Trim(s, "[]"), strconv.Itoa(APIPort), nil
}

// JoinHub asks the hub at addr (host, host:port, or http(s)://...) to let this
// machine in, and gives the answer with the hub record. When req.Tunnel is
// true, Tailscale is optional: if whois is unavailable, the hub is identified
// by its address and the member authenticates with the token the hub mints.
func JoinHub(ctx context.Context, addr string, req JoinRequest) (JoinAnswer, Hub, error) {
	var hub Hub
	var base string
	var err error
	if req.Tunnel {
		hub, base, err = hubAtTunnel(ctx, addr)
	} else {
		hub, base, err = hubAt(ctx, addr)
	}
	if err != nil {
		return JoinAnswer{}, Hub{}, err
	}
	if !req.Tunnel || !strings.HasPrefix(hub.ID, "hub-") {
		if self, err := selfID(ctx); err == nil && self == hub.ID {
			return JoinAnswer{}, Hub{}, errors.New("that is this machine: join from the machine that should run agents, with the hub's address")
		}
	}
	if req.Tunnel && req.MemberToken == "" {
		for _, o := range LoadHubs() {
			if (o.Addr == hub.Addr || o.Addr == base) && o.Token != "" {
				req.MemberToken = o.Token
				break
			}
		}
	}
	body, err := json.Marshal(req)
	if err != nil {
		return JoinAnswer{}, Hub{}, err
	}
	var ans JoinAnswer
	if err := postHub(ctx, base+"/v1/join", req.MemberToken, body, &ans); err != nil {
		return JoinAnswer{}, Hub{}, err
	}
	if ans.Name == "" || ans.Name != MemberName(ans.Name) {
		return JoinAnswer{}, Hub{}, fmt.Errorf("the hub gave a name Hagos cannot use (%q): is it a newer Hagos?", config.Truncate(ans.Name, 60))
	}
	hub.Name, hub.Added = config.FirstNonEmpty(MemberName(ans.Hub), hub.Name), time.Now()
	if req.Tunnel {
		if ans.Token == "" {
			return JoinAnswer{}, Hub{}, errors.New("this hub does not support --tunnel yet: update Hagos on the hub")
		}
		hub.Tunnel = true
		hub.Token = ans.Token
	}
	return ans, hub, nil
}

// LeaveHub tells the hub at addr that this machine is gone.
func LeaveHub(ctx context.Context, addr string) error {
	return LeaveHubWithToken(ctx, addr, "")
}

// LeaveHubWithToken tells the hub at addr that this machine is gone,
// authenticating with token when this machine is not on the hub's tailnet.
func LeaveHubWithToken(ctx context.Context, addr, token string) error {
	if token != "" {
		_, _, base, err := HubBaseURL(addr)
		if err != nil {
			return err
		}
		return postHub(ctx, base+"/v1/leave", token, []byte("{}"), nil)
	}
	_, base, err := hubAt(ctx, addr)
	if err != nil {
		return err
	}
	return postHub(ctx, base+"/v1/leave", "", []byte("{}"), nil)
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return ip != nil && ip.IsLoopback()
}

func hubAtTunnel(ctx context.Context, addr string) (Hub, string, error) {
	if hub, base, err := hubAt(ctx, addr); err == nil {
		hub.Tunnel = true
		return hub, base, nil
	}
	scheme, hostPort, base, err := HubBaseURL(addr)
	if err != nil {
		return Hub{}, "", err
	}
	host, _, _ := net.SplitHostPort(hostPort)
	if scheme != "https" && !isLoopbackHost(host) {
		return Hub{}, "", fmt.Errorf("joining %s without Tailscale requires https:// (or a tailnet or localhost address) so tokens and commands are encrypted", host)
	}
	storedAddr := hostPort
	if scheme == "https" {
		storedAddr = base
	}
	return Hub{ID: "hub-" + hostPort, Name: strings.Split(host, ".")[0], Addr: storedAddr, Tunnel: true}, base, nil
}

// whoIs, selfID and lookupHost are swapped in tests.
var (
	whoIs      = WhoIs
	selfID     = TailscaleID
	lookupHost = net.DefaultResolver.LookupHost
)

// hubAt finds the tailnet node at addr.
func hubAt(ctx context.Context, addr string) (Hub, string, error) {
	host, port, err := HubAddr(addr)
	if err != nil {
		return Hub{}, "", err
	}
	ip := host
	if net.ParseIP(host) == nil {
		ips, err := lookupHost(ctx, host)
		if err != nil || len(ips) == 0 {
			return Hub{}, "", fmt.Errorf("cannot find %s: is this machine on the hub's tailnet? (tailscale status)", host)
		}
		ip = ips[0]
		for _, c := range ips { // the tailnet address, IPv4: where the hub listens
			if p := net.ParseIP(c); p != nil && p.To4() != nil {
				ip = c
				break
			}
		}
	}
	hostPort := net.JoinHostPort(ip, port)
	who, err := whoIs(ctx, hostPort)
	if err != nil {
		return Hub{}, "", fmt.Errorf("%s is not a machine on this tailnet: %w", host, err)
	}
	return Hub{ID: who.NodeID, Name: strings.Split(who.Node, ".")[0], Addr: hostPort}, "http://" + hostPort, nil
}

func postHub(ctx context.Context, url, token string, body []byte, v any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(ProtocolHeader, strconv.Itoa(ProtocolVersion))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := apiClient.Do(req)
	if err != nil {
		return fmt.Errorf("the hub does not answer: %w (does its watch service run, and does the Tailscale ACL let this machine reach tcp port %d there?)", err, APIPort)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("the hub said no: %s", config.FirstNonEmpty(strings.TrimSpace(string(data)), resp.Status))
	}
	if v == nil {
		return nil
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(v); err != nil {
		return fmt.Errorf("unexpected answer from the hub: %w", err)
	}
	return nil
}

// --- forgetting members that went away ---

// awayTimes is how long the watch has seen each member offline. It counts
// only time the watch was looking: a hub that slept through the night (a
// laptop) has not seen its members away for a night.
type awayTimes struct {
	last   time.Time                // the look before this one
	away   map[string]time.Duration // by member
	joined map[string]time.Time     // the Seen each count is for
}

// maxAwayStep is the longest time between two looks that still counts:
// looks come once a minute.
const maxAwayStep = 2 * time.Minute

// forgetGone removes the members the watch has seen offline for longer than
// their invite allows, and gives their names.
func (a *awayTimes) forgetGone(online func(name string) bool, now time.Time) []string {
	if a.away == nil {
		a.away, a.joined = map[string]time.Duration{}, map[string]time.Time{}
	}
	step := now.Sub(a.last)
	if a.last.IsZero() || step < 0 || step > maxAwayStep {
		step = 0 // the first look, or the watch was not looking (the hub slept)
	}
	a.last = now
	var gone []string
	live := map[string]bool{}
	for _, m := range Members() {
		live[m.Name] = true
		if online(m.Name) || !a.joined[m.Name].Equal(m.Seen) {
			// Online, or it joined (again) since the last look: from zero.
			a.away[m.Name], a.joined[m.Name] = 0, m.Seen
			continue
		}
		a.away[m.Name] += step
		if m.Forget <= 0 || a.away[m.Name] < time.Duration(m.Forget)*time.Second {
			continue
		}
		if removeMemberSeen(m.Name, m.Seen) {
			gone = append(gone, m.Name)
			live[m.Name] = false
		}
	}
	for name := range a.away {
		if !live[name] {
			delete(a.away, name)
			delete(a.joined, name)
		}
	}
	return gone
}
