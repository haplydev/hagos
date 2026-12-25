package main

// Deploys: a deploy tool (a CI job, a script, your own tool) tells Hagos
// that a repo was deployed, with POST /hooks/deploy on the watch service.
// Hagos then sends a deployed event with the PRs that went live, which
// it finds in its own table of merged PRs. Hagos knows no deploy tool.
// See docs/deploy-plan.md and docs/deploys.md.

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/store"
)

const (
	deployKeep     = 30 * 24 * time.Hour // merged PRs, deploys and the senders' ids are kept this long
	deployBodyMax  = 64 << 10
	deployErrorMax = 4000
	deployURLMax   = 2048
	deployRepoMax  = 200
)

var (
	deployRepoRe   = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
	deploySHARe    = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)
	deployNameRe   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,63}$`) // env and app
	deploySenderRe = regexp.MustCompile(`^[\x21-\x7e]{1,200}$`)
)

// deploysUsed is true once the hook got a deploy (in the last 30 days, at
// the start). The watch then follows the PRs, so it knows the merged ones
// when the next deploy comes.
var deploysUsed atomic.Bool

// A deploy whose PRs cannot be known yet (the watch has not asked GitHub
// about the merged PRs since the deploy came, or git fetch failed) waits,
// and is tried again after deployRetryMin, then twice as long each time,
// at most deployRetryMax. After deployWaitMax from the deploy, its event
// goes out with what is known, and prs_unknown says why. Variables for
// tests.
var (
	deployWaitMax  = 5 * time.Minute
	deployRetryMin = 5 * time.Second
	deployRetryMax = time.Minute
)

// prLooks is what the event watcher asked GitHub about the PRs, so a
// deploy knows when the PRs merged before it are in the table.
var prLooks = newPRLookLog()

type prLookLog struct {
	mu       sync.Mutex
	checked  time.Time            // when the last look at all followed repos started
	followed map[string]bool      // the repos that look followed (with a worktree)
	answered map[string]time.Time // repo → when GitHub was last asked and answered
	ask      map[string]bool      // repos a deploy waits for: look now
}

func newPRLookLog() *prLookLog {
	return &prLookLog{followed: map[string]bool{}, answered: map[string]time.Time{}, ask: map[string]bool{}}
}

// record notes a look that started at start, and the repos it got answers
// for, with when each was asked.
func (l *prLookLog) record(start time.Time, followed map[string]bool, answered map[string]time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.checked, l.followed = start, followed
	maps.Copy(l.answered, answered)
	for repo := range l.answered {
		if !followed[repo] {
			delete(l.answered, repo)
		}
	}
}

// request asks the next look to ask GitHub about repo, also within the
// minute.
func (l *prLookLog) request(repo string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.ask[repo] = true
}

// takeAsk tells whether a deploy asked for repo, and forgets it.
func (l *prLookLog) takeAsk(repo string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	asked := l.ask[repo]
	delete(l.ask, repo)
	return asked
}

// seenSince tells whether the merged PRs of repo are in the table as of t:
// a look started after t, and when it follows repo (a worktree there), it
// asked GitHub about it after t too. A repo with no worktree has no PR the
// watch could still find.
func (l *prLookLog) seenSince(repo string, t time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return !l.checked.Before(t) && (!l.followed[repo] || !l.answered[repo].Before(t))
}

// --- the token ---

func hookTokenFile() string { return filepath.Join(config.StateDir(), "hook-token") }

// readHookToken is the token a hook caller must send, or "" when none was
// made yet.
func readHookToken() (string, error) {
	data, err := os.ReadFile(hookTokenFile())
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	return strings.TrimSpace(string(data)), err
}

// hookToken is the token, made the first time; renew makes a new one.
// made tells that it made one.
func hookToken(renew bool) (token string, made bool, err error) {
	path := hookTokenFile()
	if !renew {
		if t, err := readHookToken(); err != nil || t != "" {
			return t, false, err
		}
	}
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	token = hex.EncodeToString(b)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", false, err
	}
	if renew {
		return token, true, config.WriteFileAtomic(path, []byte(token+"\n"), 0o600)
	}
	// Two at once must not each print a token of their own, so the new
	// file is linked in place only when there is none.
	tmp, err := os.CreateTemp(filepath.Dir(path), ".hook-token-*.tmp") // mode 0600
	if err != nil {
		return "", false, err
	}
	defer os.Remove(tmp.Name())
	_, werr := tmp.WriteString(token + "\n")
	if err := errors.Join(werr, tmp.Close()); err != nil {
		return "", false, err
	}
	err = os.Link(tmp.Name(), path)
	if errors.Is(err, fs.ErrExist) {
		t, err := readHookToken()
		if err == nil && t == "" {
			err = fmt.Errorf("%s is empty; hagos hooks token --new makes a new token", config.Tilde(path))
		}
		return t, false, err
	}
	if err != nil {
		return "", false, err
	}
	return token, true, nil
}

// hooksCmd is `hagos hooks token [--new]`.
func hooksCmd(args []string, renew bool) error {
	if len(args) != 1 || args[0] != "token" {
		return errors.New("usage: hagos hooks token [--new]")
	}
	t, made, err := hookToken(renew)
	if err != nil {
		return fmt.Errorf("the hook token: %w", err)
	}
	switch {
	case made && renew:
		fmt.Fprintln(os.Stderr, "A new token. The old one no longer works: give this one to your deploy tool.")
	case made:
		fmt.Fprintf(os.Stderr, "Made the token (in %s).\n", config.Tilde(hookTokenFile()))
	}
	fmt.Println(t)
	return nil
}

// hookAuth checks the token r has. msg says what is wrong.
func hookAuth(r *http.Request) (ok bool, msg string) {
	want, err := readHookToken()
	if err != nil {
		return false, "the token on this machine cannot be read: " + err.Error()
	}
	if want == "" {
		return false, "no token on this machine yet: run hagos hooks token there, and send it as Authorization: Bearer <token>"
	}
	got, found := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !found || got == "" {
		return false, "send the token as Authorization: Bearer <token> (hagos hooks token prints it)"
	}
	if subtle.ConstantTimeCompare([]byte(strings.TrimSpace(got)), []byte(want)) != 1 {
		return false, "wrong token (hagos hooks token prints the right one)"
	}
	return true, ""
}

// --- the webhook ---

// deployRequest is the body of POST /hooks/deploy.
type deployRequest struct {
	Repo     string `json:"repo"`
	Commit   string `json:"commit"`
	Env      string `json:"env"`
	App      string `json:"app"`
	URL      string `json:"url"`
	Previous string `json:"previous"`
	Status   string `json:"status"`
	Error    string `json:"error"`
	ID       string `json:"id"`
}

// deployRow is a deploy as the state database keeps it.
type deployRow struct {
	Number   int64
	At       time.Time
	Repo     string // GitHub owner/name, as the repo's origin has it
	Path     string // the repo's main checkout here
	Env      string
	App      string
	Commit   string
	Previous string // what was live before: the sender's, else the last succeeded deploy's
	First    bool   // no previous: nothing to compare with
	Status   string // succeeded, failed
	URL      string
	Error    string
	SenderID string
}

// eventDeploy is the deploy in a deployed or deploy_failed event.
type eventDeploy struct {
	Number   int64  `json:"number"` // Hagos' number for it, as the hook answered
	ID       string `json:"id,omitempty"`
	Commit   string `json:"commit"`
	Previous string `json:"previous,omitempty"` // none on the first deploy
	Env      string `json:"env"`
	App      string `json:"app"`
	URL      string `json:"url,omitempty"` // as the sender says; nothing checks it
	Rollback bool   `json:"rollback"`
}

// deployHook serves POST /hooks/deploy.
type deployHook struct {
	cfg config.Config
	run *deployRunner
	// findRepo is the repo here with that GitHub owner/name: its name as
	// origin has it, and its main checkout. A variable for tests.
	findRepo func(slug string) (name, path string, ok bool)

	mu      sync.Mutex
	repos   map[string][2]string // lower-case owner/name → name, path
	reposAt time.Time
}

func newDeployHook(cfg config.Config, run *deployRunner) *deployHook {
	h := &deployHook{cfg: cfg, run: run}
	h.findRepo = h.knownRepo
	return h
}

// knownRepo finds the repo among the ones Hagos knows. The list is kept
// a minute; a name it does not have makes a new list, at most every 10
// seconds.
func (h *deployHook) knownRepo(slug string) (string, string, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	key := strings.ToLower(slug)
	e, ok := h.repos[key]
	age := time.Since(h.reposAt)
	if (ok && age < time.Minute) || (!ok && h.repos != nil && age < 10*time.Second) {
		return e[0], e[1], ok
	}
	h.repos = map[string][2]string{}
	for _, kr := range config.KnownRepos(h.cfg) {
		if s := git.RepoSlug(kr.Path); s != "" {
			if _, dup := h.repos[strings.ToLower(s)]; !dup {
				h.repos[strings.ToLower(s)] = [2]string{s, kr.Path}
			}
		}
	}
	h.reposAt = time.Now()
	e, ok = h.repos[key]
	return e[0], e[1], ok
}

func (h *deployHook) handler() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("POST /hooks/deploy", h.serveDeploy)
	return m
}

func hookAnswer(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func hookError(w http.ResponseWriter, code int, msg string) {
	hookAnswer(w, code, map[string]string{"error": msg})
}

func (h *deployHook) serveDeploy(w http.ResponseWriter, r *http.Request) {
	if ok, msg := hookAuth(r); !ok {
		w.Header().Set("WWW-Authenticate", "Bearer")
		hookError(w, http.StatusUnauthorized, msg)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, deployBodyMax)
	var req deployRequest
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		hookError(w, http.StatusBadRequest, "the body is not a deploy: "+err.Error())
		return
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		hookError(w, http.StatusBadRequest, "send one JSON object")
		return
	}
	d, err := h.check(req)
	if err != nil {
		hookError(w, http.StatusBadRequest, err.Error())
		return
	}
	db, err := store.Default()
	if err != nil {
		hookError(w, http.StatusInternalServerError, "could not keep the deploy: "+err.Error())
		return
	}
	num, dup, err := insertDeploy(db, d, time.Now())
	if err != nil {
		hookError(w, http.StatusInternalServerError, "could not keep the deploy: "+err.Error())
		return
	}
	deploysUsed.Store(true)
	if !dup {
		logf("deploy %d: %s %s at %s (%s)", num, d.Repo, deployWhere(d.Env, d.App), shortSHA(d.Commit), d.Status)
		if h.run != nil {
			h.run.kick(d.Repo)
		}
	}
	hookAnswer(w, http.StatusAccepted, map[string]any{"number": num, "duplicate": dup})
}

// check turns the request into a deploy, or says what is wrong with it.
func (h *deployHook) check(req deployRequest) (deployRow, error) {
	d := deployRow{Env: config.FirstNonEmpty(req.Env, "production"), App: req.App, URL: req.URL,
		Status: config.FirstNonEmpty(req.Status, "succeeded"), Error: req.Error, SenderID: req.ID,
		Commit: strings.ToLower(req.Commit), Previous: strings.ToLower(req.Previous)}
	switch {
	case req.Repo == "":
		return d, errors.New("repo is needed: the GitHub owner/name")
	case len(req.Repo) > deployRepoMax || !deployRepoRe.MatchString(req.Repo):
		return d, errors.New("repo must be the GitHub owner/name, like hanse/faktura")
	}
	name, path, ok := h.findRepo(req.Repo)
	if !ok {
		return d, fmt.Errorf("Hagos finds no repo %s on this machine (hagos repos lists the ones it finds)", req.Repo)
	}
	d.Repo, d.Path = name, path
	switch {
	case d.Commit == "":
		return d, errors.New("commit is needed: the full SHA that is live now")
	case !deploySHARe.MatchString(d.Commit):
		return d, errors.New("commit must be a full SHA (40 hex digits)")
	case d.Previous != "" && !deploySHARe.MatchString(d.Previous):
		return d, errors.New("previous must be a full SHA (40 hex digits)")
	case !deployNameRe.MatchString(d.Env):
		return d, errors.New("env must be a name of at most 64 letters, digits and . _ / -")
	case d.App != "" && !deployNameRe.MatchString(d.App):
		return d, errors.New("app must be a name of at most 64 letters, digits and . _ / -")
	case d.Status != "succeeded" && d.Status != "failed":
		return d, errors.New("status must be succeeded or failed")
	case d.Error != "" && d.Status != "failed":
		return d, errors.New("error is only for status failed")
	case len(d.Error) > deployErrorMax:
		return d, fmt.Errorf("error is at most %d bytes", deployErrorMax)
	case d.SenderID != "" && !deploySenderRe.MatchString(d.SenderID):
		return d, errors.New("id must be at most 200 printable ASCII characters, no spaces")
	}
	if d.URL != "" {
		u, err := url.Parse(d.URL)
		if len(d.URL) > deployURLMax || err != nil || u.Scheme != "https" || u.Host == "" {
			return d, fmt.Errorf("url must be an https:// URL of at most %d bytes", deployURLMax)
		}
	}
	return d, nil
}

// insertDeploy keeps the deploy and gives its number. A deploy that was
// had already (the same id, or without an id the same as the last one of
// the app) is not kept again: dup is true, and num the one there is.
func insertDeploy(db *sql.DB, d deployRow, now time.Time) (num int64, dup bool, err error) {
	cutoff := now.Add(-deployKeep).Unix()
	err = store.Tx(db, func(tx *sql.Tx) error {
		if d.SenderID != "" {
			// Per env and app: one CI run (its id) may deploy staging,
			// then production.
			err := tx.QueryRow(`SELECT id FROM deploys WHERE repo = ? AND env = ? AND app = ? AND sender_id = ? AND at >= ? ORDER BY id DESC LIMIT 1`,
				d.Repo, d.Env, d.App, d.SenderID, cutoff).Scan(&num)
			if err == nil {
				dup = true
				return nil
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		} else {
			var sha, status string
			err := tx.QueryRow(`SELECT id, sha, status FROM deploys WHERE repo = ? AND env = ? AND app = ? ORDER BY id DESC LIMIT 1`,
				d.Repo, d.Env, d.App).Scan(&num, &sha, &status)
			if err == nil && sha == d.Commit && status == d.Status {
				dup = true
				return nil
			}
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		// What was live before: a failed deploy never changed it.
		if d.Previous == "" {
			err := tx.QueryRow(`SELECT sha FROM deploys WHERE repo = ? AND env = ? AND app = ? AND status = 'succeeded' ORDER BY id DESC LIMIT 1`,
				d.Repo, d.Env, d.App).Scan(&d.Previous)
			switch {
			case errors.Is(err, sql.ErrNoRows):
				d.First = true
			case err != nil:
				return err
			}
		}
		res, err := tx.Exec(`INSERT INTO deploys (at, repo, path, env, app, sha, previous, first, status, url, error, sender_id)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			now.Unix(), d.Repo, d.Path, d.Env, d.App, d.Commit, d.Previous, d.First, d.Status, d.URL, d.Error, d.SenderID)
		if err != nil {
			return err
		}
		if num, err = res.LastInsertId(); err != nil {
			return err
		}
		// Old deploys go, but not the last one of an app, nor its last
		// succeeded one: the next deploy compares with them.
		_, err = tx.Exec(`DELETE FROM deploys WHERE at < ? AND done = 1
			AND id NOT IN (SELECT MAX(id) FROM deploys GROUP BY repo, env, app)
			AND id NOT IN (SELECT MAX(id) FROM deploys WHERE status = 'succeeded' GROUP BY repo, env, app)`, cutoff)
		return err
	})
	return num, dup, err
}

func deployWhere(env, app string) string {
	if app == "" {
		return env
	}
	return env + "/" + app
}

func shortSHA(sha string) string { return sha[:min(len(sha), 12)] }

// --- the events ---

// deployRunner sends the event of each deploy, in order per repo, on its
// own goroutine per repo: finding the PRs can need a git fetch.
type deployRunner struct {
	mu    sync.Mutex
	ctx   context.Context // nil until start
	repos map[string]*deployDrain
}

type deployDrain struct{ running, again bool }

func newDeployRunner() *deployRunner { return &deployRunner{repos: map[string]*deployDrain{}} }

// start sends the events of the deploys that were not sent when the watch
// service stopped, and from now on of new ones, until ctx is done.
func (dr *deployRunner) start(ctx context.Context) {
	dr.mu.Lock()
	dr.ctx = ctx
	dr.mu.Unlock()
	db, err := store.Default()
	if err != nil {
		logf("deploys: %v", err)
		return
	}
	var recent int
	if db.QueryRow(`SELECT COUNT(*) FROM deploys WHERE at >= ?`, time.Now().Add(-deployKeep).Unix()).Scan(&recent) == nil && recent > 0 {
		deploysUsed.Store(true)
	}
	repos, err := pendingDeployRepos(db)
	if err != nil {
		logf("deploys: %v", err)
	}
	for _, repo := range repos {
		dr.kick(repo)
	}
}

func pendingDeployRepos(db *sql.DB) ([]string, error) {
	rows, err := db.Query(`SELECT DISTINCT repo FROM deploys WHERE done = 0 ORDER BY repo`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var repo string
		if err := rows.Scan(&repo); err != nil {
			return nil, err
		}
		out = append(out, repo)
	}
	return out, rows.Err()
}

// kick sends the waiting deploys of repo. When they are being sent already,
// that goes on once more after, so none waits until the next deploy.
func (dr *deployRunner) kick(repo string) {
	dr.mu.Lock()
	defer dr.mu.Unlock()
	if dr.ctx == nil {
		return // start sends it
	}
	st := dr.repos[repo]
	if st == nil {
		st = &deployDrain{}
		dr.repos[repo] = st
	}
	if st.running {
		st.again = true
		return
	}
	st.running = true
	ctx := dr.ctx
	goSafe("deploys of "+repo, func() {
		defer func() {
			if v := recover(); v != nil {
				dr.mu.Lock()
				st.running = false
				dr.mu.Unlock()
				panic(v)
			}
		}()
		for {
			dr.drain(ctx, repo)
			dr.mu.Lock()
			again := st.again && ctx.Err() == nil
			st.again = false
			if !again {
				// In the same lock as the look at again: a kick after
				// this starts a new drain.
				st.running = false
			}
			dr.mu.Unlock()
			if !again {
				return
			}
		}
	})
}

// drain sends the events of repo's waiting deploys, oldest first. Each is
// marked done after its event went out, so one the watch service had not
// sent when it stopped is sent when it starts again.
func (dr *deployRunner) drain(ctx context.Context, repo string) {
	// Plugins must have said what they want, or the event only goes to
	// the log.
	select {
	case <-events.ready:
	case <-ctx.Done():
		return
	}
	db, err := store.Default()
	if err != nil {
		logf("deploys: %v", err)
		return
	}
	for ctx.Err() == nil {
		d, ok, err := nextDeploy(db, repo)
		if err != nil {
			logf("deploys of %s: %v", repo, err)
			return
		}
		if !ok {
			return
		}
		ev, ok := waitDeployEvent(ctx, db, d)
		if !ok {
			return // stopped: sent at the next start
		}
		emitEvent(ev)
		if _, err := db.Exec(`UPDATE deploys SET done = 1 WHERE id = ?`, d.Number); err != nil {
			logf("deploy %d of %s: could not mark it sent: %v", d.Number, repo, err)
			return
		}
	}
}

func nextDeploy(db *sql.DB, repo string) (deployRow, bool, error) {
	var d deployRow
	var at int64
	err := db.QueryRow(`SELECT id, at, repo, path, env, app, sha, previous, first, status, url, error, sender_id
		FROM deploys WHERE done = 0 AND repo = ? ORDER BY id LIMIT 1`, repo).
		Scan(&d.Number, &at, &d.Repo, &d.Path, &d.Env, &d.App, &d.Commit, &d.Previous, &d.First, &d.Status, &d.URL, &d.Error, &d.SenderID)
	if errors.Is(err, sql.ErrNoRows) {
		return d, false, nil
	}
	d.At = time.Unix(at, 0)
	return d, err == nil, err
}

// waitDeployEvent is d's event, once its PRs are known, or deployWaitMax
// after the deploy came with what is known then. ok is false when ctx
// ended first.
func waitDeployEvent(ctx context.Context, db *sql.DB, d deployRow) (ev pluginEvent, ok bool) {
	wait := deployRetryMin
	for {
		ev, unknown := deployEvent(db, d)
		if unknown == "" || time.Since(d.At) >= deployWaitMax {
			ev.PRsUnknown = unknown
			logf("deploy %d of %s: %s", d.Number, d.Repo, deployNews(ev))
			return ev, true
		}
		prLooks.request(d.Repo)
		select {
		case <-ctx.Done():
			return ev, false
		case <-time.After(wait):
		}
		wait = min(wait*2, deployRetryMax)
	}
}

// deployNews is what the watch log says about a deploy's event.
func deployNews(ev pluginEvent) string {
	d := ev.Deploy
	switch {
	case ev.Type == "deploy_failed":
		return "failed"
	case ev.PRsUnknown != "":
		return fmt.Sprintf("%s known; it may have more: %s", config.Plural(len(ev.PRs), "PR"), ev.PRsUnknown)
	case d.Previous == "":
		return "the first one of " + deployWhere(d.Env, d.App) + ", so no PRs"
	case d.Commit == d.Previous:
		return "the same commit again"
	case d.Rollback:
		return "a rollback"
	}
	return config.Plural(len(ev.PRs), "PR") + " live"
}

// deployEvent is the deployed or deploy_failed event of d, with the PRs
// that went live. The PRs come from the table of merged PRs, never from
// the sender. unknown says why prs may miss some, for now.
func deployEvent(db *sql.DB, d deployRow) (ev pluginEvent, unknown string) {
	ev = pluginEvent{Type: "deployed", Machine: fleet.LocalName(), Repo: d.Repo,
		Deploy: &eventDeploy{Number: d.Number, ID: d.SenderID, Commit: d.Commit, Previous: d.Previous, Env: d.Env, App: d.App, URL: d.URL}}
	if d.Status == "failed" {
		ev.Type, ev.Error = "deploy_failed", d.Error
		return ev, ""
	}
	ev.PRs = []eventPR{}
	// The first deploy has nothing to compare with: else all the PRs of
	// the last 30 days would be news. The same commit again is a redeploy.
	if d.First || d.Previous == "" || d.Commit == d.Previous {
		return ev, ""
	}
	prs, rollback, err := livePRs(db, d)
	if err != nil {
		return ev, err.Error()
	}
	ev.Deploy.Rollback = rollback
	ev.PRs = append(ev.PRs, prs...)
	// A PR merged right before the deploy may not be in the table yet.
	if !rollback && !prLooks.seenSince(d.Repo, d.At) {
		return ev, "GitHub was not asked about the merged PRs since the deploy came"
	}
	return ev, ""
}

// livePRs are the merged PRs whose merge commit is in d.Commit and not in
// d.Previous. A rollback (d.Commit is before d.Previous) has none. When
// the two went apart (a force push, another branch), it is what d.Commit
// has and their merge base does not.
func livePRs(db *sql.DB, d deployRow) (prs []eventPR, rollback bool, err error) {
	if err := haveCommits(d.Path, d.Commit, d.Previous); err != nil {
		return nil, false, err
	}
	if rollback, err = isAncestor(d.Path, d.Commit, d.Previous); err != nil || rollback {
		return nil, rollback, err
	}
	out, err := git.Run(d.Path, "rev-list", d.Previous+".."+d.Commit)
	if err != nil {
		return nil, false, err
	}
	live := map[string]bool{}
	for line := range strings.Lines(out) {
		live[strings.TrimSpace(line)] = true
	}
	rows, err := db.Query(`SELECT number, url, title, sha FROM merged_prs WHERE repo = ? AND merged_at >= ? ORDER BY number`,
		d.Repo, time.Now().Add(-deployKeep).Unix())
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	for rows.Next() {
		var pr eventPR
		if err := rows.Scan(&pr.Number, &pr.URL, &pr.Title, &pr.Commit); err != nil {
			return nil, false, err
		}
		if live[pr.Commit] {
			prs = append(prs, pr)
		}
	}
	return prs, false, rows.Err()
}

// haveCommits makes sure the repo has the commits: a git fetch when one is
// missing, one per deploy.
func haveCommits(dir string, shas ...string) error {
	missing := func() string {
		for _, sha := range shas {
			if !hasCommit(dir, sha) {
				return sha
			}
		}
		return ""
	}
	if missing() == "" {
		return nil
	}
	if _, err := git.RunCtx(dir, "fetch", "--quiet", "origin"); err != nil {
		return err
	}
	if sha := missing(); sha != "" {
		return fmt.Errorf("%s has no commit %s, also after git fetch", config.Tilde(dir), shortSHA(sha))
	}
	return nil
}

// hasCommit tells whether the repo has the commit now, without a fetch.
func hasCommit(dir, sha string) bool {
	_, err := git.Run(dir, "cat-file", "-e", sha+"^{commit}")
	return err == nil
}

// isAncestor tells whether commit a is in b's history.
func isAncestor(dir, a, b string) (bool, error) {
	cmd := exec.Command("git", "-C", dir, "merge-base", "--is-ancestor", a, b)
	out, err := cmd.CombinedOutput()
	if ee := (*exec.ExitError)(nil); errors.As(err, &ee) && ee.ExitCode() == 1 {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("git merge-base --is-ancestor: %s", config.FirstNonEmpty(strings.TrimSpace(string(out)), err.Error()))
	}
	return true, nil
}

// --- the table of merged PRs ---

// keepMerged keeps the merged PRs the watch sees in the table of merged
// PRs, each once while the watch runs. The worktree goes about a minute
// after the merge (auto gc), so the PR must be kept for the deploy.
func (ew *eventWatcher) keepMerged(cur map[string]worktreeState, gone []worktreeState) {
	seen := map[string]bool{}
	var news []worktreeState
	visit := func(w worktreeState) {
		if w.PRState != "MERGED" || w.GitHub == "" || w.PRCommit == "" {
			return
		}
		key := fmt.Sprintf("%s#%d", w.GitHub, w.PR)
		if seen[key] {
			return
		}
		seen[key] = true
		if !ew.merged[key] {
			news = append(news, w)
		}
	}
	for _, key := range config.SortedKeys(cur) {
		visit(cur[key])
	}
	for _, g := range gone {
		visit(g)
	}
	if len(news) > 0 {
		if err := keepMergedPRs(news, time.Now()); err != nil {
			ew.warnOnce("events: could not keep the merged PRs: " + err.Error())
			for _, w := range news {
				delete(seen, fmt.Sprintf("%s#%d", w.GitHub, w.PR)) // again next time
			}
		}
	}
	ew.merged = seen
}

func keepMergedPRs(ws []worktreeState, now time.Time) error {
	db, err := store.Default()
	if err != nil {
		return err
	}
	return store.Tx(db, func(tx *sql.Tx) error {
		for _, w := range ws {
			if _, err := tx.Exec(`INSERT INTO merged_prs (repo, number, url, title, sha, merged_at) VALUES (?, ?, ?, ?, ?, ?)
				ON CONFLICT (repo, number) DO UPDATE SET url = excluded.url, title = excluded.title, sha = excluded.sha`,
				w.GitHub, w.PR, w.PRURL, w.PRTitle, w.PRCommit, now.Unix()); err != nil {
				return err
			}
		}
		_, err := tx.Exec(`DELETE FROM merged_prs WHERE merged_at < ?`, now.Add(-deployKeep).Unix())
		return err
	})
}
