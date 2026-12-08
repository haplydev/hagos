package fleet

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/hanse/agentctl/internal/config"
)

// Claims: ask-then-confirm for new work. Placement picks a machine from
// what the hub knows, which can be a moment old, and two starts at once
// would both see the same free place. So before work starts on a machine
// with max_agents or max_working, the hub asks that machine for room. The
// machine counts its agents and the room it already gave, under its start
// lock, and says yes (a claim) or that it is full. The hub then goes to the
// next machine. The start that follows names the claim (--claim), and it
// counts until that start ends; a claim nobody uses runs out.
//
// POST /v1/claim    {"max_agents", "max_working"} → {"id"} or {"full"};
//                   {"release": id} drops a claim a start did not use
// agentctl node claim, the same over ssh

// Limits are a machine's max_agents and max_working, as the hub that asks
// knows them (0: no limit).
type Limits struct {
	MaxAgents  int `json:"max_agents,omitempty"`
	MaxWorking int `json:"max_working,omitempty"`
}

// ClaimRequest is what a hub sends to ask for room, or to give it back.
type ClaimRequest struct {
	Limits
	Release string `json:"release,omitempty"` // drop this claim: its start did not happen
}

// LimitsOf are the limits m has in this hub's config.
func LimitsOf(m Machine) Limits {
	return Limits{MaxAgents: m.Cfg.MaxAgents, MaxWorking: m.Cfg.MaxWorking}
}

// ClaimAnswer is what a machine says when asked for room: a claim, or why
// not.
type ClaimAnswer struct {
	ID      string `json:"id,omitempty"`
	Full    string `json:"full,omitempty"` // why there is no room; "" with an ID
	Agents  int    `json:"agents"`         // agents there now, and the room it gave before
	Working int    `json:"working"`
}

// claimTTL is how long a claim no start took over counts. The hub may ask
// you to clone the repo there first, or send files.
const claimTTL = 5 * time.Minute

// claimMaxStart is the longest a claim a start took over counts: no start
// takes that long, and the start's process ID may be another process's by
// then.
const claimMaxStart = 2 * time.Hour

// claim is room a machine gave for a start.
type claim struct {
	ID  string    `json:"id"`
	At  time.Time `json:"at"`
	PID int       `json:"pid,omitempty"` // the start that took it over; it counts while that runs
}

func claimsDir() string { return filepath.Join(config.StateDir(), "claims") }

var claimIDRe = regexp.MustCompile(`^[a-f0-9]{16}$`)

// liveClaims reads the claims that still count, and removes the others.
func liveClaims(now time.Time) []claim {
	entries, err := os.ReadDir(claimsDir())
	if err != nil {
		return nil
	}
	var live []claim
	for _, e := range entries {
		path := filepath.Join(claimsDir(), e.Name())
		id, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || !claimIDRe.MatchString(id) {
			continue // a temp file of a write, or not ours
		}
		var c claim
		data, err := os.ReadFile(path)
		if err != nil || json.Unmarshal(data, &c) != nil || c.ID != id {
			_ = os.Remove(path)
			continue
		}
		age := now.Sub(c.At)
		if c.PID != 0 && age < claimMaxStart && processAlive(c.PID) || c.PID == 0 && age < claimTTL {
			live = append(live, c)
			continue
		}
		_ = os.Remove(path)
	}
	return live
}

func processAlive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

func saveClaim(c claim) error {
	if err := os.MkdirAll(claimsDir(), 0o700); err != nil {
		return err
	}
	data, err := json.Marshal(c)
	if err != nil {
		return err
	}
	return config.WriteFileAtomic(filepath.Join(claimsDir(), c.ID+".json"), data, 0o600)
}

// Room says whether a machine with these agents, these at work, and these
// open claims has room under lim, and why not.
func Room(lim Limits, agents, working, claims int) (full string) {
	switch {
	case lim.MaxAgents > 0 && agents+claims >= lim.MaxAgents:
		return fmt.Sprintf("full (%d/%d agents)", agents+claims, lim.MaxAgents)
	case lim.MaxWorking > 0 && working+claims >= lim.MaxWorking:
		return fmt.Sprintf("full (%d/%d working)", working+claims, lim.MaxWorking)
	}
	return ""
}

// TakeRoom answers a hub that asks for room under lim. lock is the start
// lock of this machine, held while it counts and keeps the claim, so two
// asks at once (from two hubs, or a hub and this machine) never both get
// the last place. count gives the agents here and how many of them work.
// A new agent works, so a claim counts for both.
func TakeRoom(lim Limits, lock func() (func(), error), count func() (agents, working int, err error)) (ClaimAnswer, error) {
	unlock, err := lock()
	if err != nil {
		return ClaimAnswer{}, err
	}
	defer unlock()
	agents, working, err := count()
	if err != nil {
		return ClaimAnswer{}, err
	}
	now := time.Now()
	open := len(liveClaims(now))
	ans := ClaimAnswer{Agents: agents + open, Working: working + open}
	if ans.Full = Room(lim, agents, working, open); ans.Full != "" {
		return ans, nil
	}
	raw := make([]byte, 8)
	if _, err := rand.Read(raw); err != nil {
		return ClaimAnswer{}, err
	}
	c := claim{ID: hex.EncodeToString(raw), At: now}
	if err := saveClaim(c); err != nil {
		return ClaimAnswer{}, fmt.Errorf("could not keep the claim: %w", err)
	}
	ans.ID = c.ID
	return ans, nil
}

// DropClaim gives back the room claim id stood for.
func DropClaim(id string) {
	if claimIDRe.MatchString(id) {
		_ = os.Remove(filepath.Join(claimsDir(), id+".json"))
	}
}

// AnswerClaim answers req: room under its limits (TakeRoom), or a claim
// given back.
func AnswerClaim(req ClaimRequest, lock func() (func(), error), count func() (agents, working int, err error)) (ClaimAnswer, error) {
	if req.Release != "" {
		DropClaim(req.Release)
		return ClaimAnswer{}, nil
	}
	return TakeRoom(req.Limits, lock, count)
}

// AdoptClaim makes the claim id count while this process runs (the start
// it was for), and returns what ends it: call that when the start is done.
// An unknown or used claim changes nothing: the hub was told yes, so the
// start goes on.
func AdoptClaim(id string) (release func()) {
	if !claimIDRe.MatchString(id) {
		return func() {}
	}
	path := filepath.Join(claimsDir(), id+".json")
	var c claim
	if data, err := os.ReadFile(path); err != nil || json.Unmarshal(data, &c) != nil || c.ID != id {
		return func() {}
	}
	c.PID, c.At = os.Getpid(), time.Now()
	if saveClaim(c) != nil {
		return func() {}
	}
	return func() { DropClaim(id) }
}

// ClaimRoom asks m for room for one start, over its node API or ssh.
func ClaimRoom(ctx context.Context, m Machine, lim Limits) (ClaimAnswer, error) {
	return sendClaim(ctx, m, ClaimRequest{Limits: lim})
}

// ReleaseClaim gives the room of claim id on m back, for a start that did
// not happen. When m does not answer, the claim runs out by itself.
func ReleaseClaim(m Machine, id string) {
	if id == "" {
		return
	}
	if m.Local {
		DropClaim(id)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, _ = sendClaim(ctx, m, ClaimRequest{Release: id})
}

func sendClaim(ctx context.Context, m Machine, req ClaimRequest) (ClaimAnswer, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return ClaimAnswer{}, err
	}
	var ans ClaimAnswer
	resp, err := m.API(ctx, http.MethodPost, "/v1/claim", bytes.NewReader(body), JSONHeader())
	if err == nil {
		if resp.StatusCode == http.StatusNotFound {
			resp.Body.Close()
			return ClaimAnswer{}, olderClaimErr(m)
		}
		if resp.StatusCode != http.StatusOK {
			return ClaimAnswer{}, fmt.Errorf("%s: %s", m.Name, apiError(resp))
		}
		defer resp.Body.Close()
		if err := json.NewDecoder(resp.Body).Decode(&ans); err != nil {
			return ClaimAnswer{}, fmt.Errorf("%s: unexpected answer: %w", m.Name, err)
		}
		return ans, nil
	}
	if ctx.Err() != nil {
		return ClaimAnswer{}, err
	}
	out, err := m.Output(ctx, bytes.NewReader(body), "node", "claim")
	if err != nil {
		if strings.Contains(err.Error(), "unknown node command") {
			return ClaimAnswer{}, olderClaimErr(m)
		}
		return ClaimAnswer{}, err
	}
	if err := json.Unmarshal(out, &ans); err != nil {
		return ClaimAnswer{}, fmt.Errorf("%s: unexpected answer from agentctl node claim: %w", m.Name, err)
	}
	return ans, nil
}

func (s *APIServer) handleClaim(w http.ResponseWriter, r *http.Request) {
	if s.deps.Claim == nil {
		http.Error(w, "this machine does not give room", http.StatusNotFound)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	var req ClaimRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, `send {"max_agents", "max_working"} or {"release"}`, http.StatusBadRequest)
		return
	}
	ans, err := s.deps.Claim(req)
	if err != nil {
		http.Error(w, "could not count the agents here: "+err.Error(), http.StatusBadGateway)
		return
	}
	writeAPIJSON(w, ans)
}

// olderClaimErr is what a hub says of a machine that does not know claims
// (no /v1/claim, no node claim).
func olderClaimErr(m Machine) error {
	return fmt.Errorf("%s runs an older agentctl, which cannot say if it has room: agentctl machine sync %s", m.Name, m.Name)
}
