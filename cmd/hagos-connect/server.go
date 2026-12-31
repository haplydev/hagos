package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/haplydev/hagos/internal/connect"
	"github.com/haplydev/hagos/internal/ourapp"
)

const (
	// pollWait is how long a hub waits for an event in one request.
	pollWait = 25 * time.Second
	// loginAge is how long it remembers whose a login is.
	loginAge = 10 * time.Minute
	// tokenPrefix is how the user tokens of GitHub Apps start. Anything
	// else, like a personal token, is refused without asking GitHub.
	tokenPrefix = "ghu_"
	// maxLogins is how many logins it remembers.
	maxLogins = 10_000
	maxBody   = 64 << 10
)

// server is Connect's HTTP side.
type server struct {
	cfg   *config
	store *store
	gh    *github
	log   *slog.Logger
	now   func() time.Time

	pollWait time.Duration

	mu     sync.Mutex
	logins map[[32]byte]login
	polls  map[int64]int // open /v1/next by user
	bell   chan struct{} // closed when there may be a new event
	kicked chan struct{} // there is something to do for run
	ready  time.Time     // when run last did all its work

	webhookReads    chan struct{}
	perInstallation *limiter[int64]
	perPerson       *limiter[int64]
	newLogins       *limiter[string] // by address: each costs a call to GitHub
	answers         *limiter[int64]  // by user
	questions       *limiter[int64]  // about repos, by user
}

type login struct {
	me    connect.Me // zero when GitHub refused it
	until time.Time
}

func newServer(cfg *config, st *store, gh *github, log *slog.Logger) *server {
	s := &server{cfg: cfg, store: st, gh: gh, log: log, now: time.Now, pollWait: pollWait,
		logins: map[[32]byte]login{}, polls: map[int64]int{}, bell: make(chan struct{}), kicked: make(chan struct{}, 1),
		webhookReads: make(chan struct{}, maxWebhookReads)}
	now := func() time.Time { return s.now() }
	s.perInstallation = newLimiter[int64](maxPerHour, 0, time.Hour, now)
	s.perPerson = newLimiter[int64](maxPerPerson, 0, time.Hour, now)
	s.newLogins = newLimiter[string](10, 300, time.Minute, now)
	s.answers = newLimiter[int64](60, 0, time.Minute, now)
	s.questions = newLimiter[int64](10, 0, time.Minute, now)
	return s
}

func (s *server) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("Hagos Connect passes mentions of @" + s.cfg.App.Slug + " to your own machine.\nhttps://hagos.dev\n"))
	})
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok\n")) })
	mux.HandleFunc("GET /readyz", s.readyz)
	mux.HandleFunc("POST /webhook", s.webhook)
	mux.HandleFunc("GET /v1/info", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, connect.Info{ClientID: s.cfg.LoginClientID, App: s.cfg.App.Slug})
	})
	mux.HandleFunc("GET /v1/whoami", s.auth(func(w http.ResponseWriter, _ *http.Request, me connect.Me) { writeJSON(w, me) }))
	mux.HandleFunc("POST /v1/repos", s.auth(s.repos))
	mux.HandleFunc("POST /v1/next", s.auth(s.next))
	mux.HandleFunc("POST /v1/take", s.auth(s.take))
	mux.HandleFunc("POST /v1/react", s.auth(s.react))
	mux.HandleFunc("POST /v1/refuse", s.auth(s.refuse))
	mux.HandleFunc("POST /v1/forget", s.auth(s.forget))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		mux.ServeHTTP(w, r)
	})
}

// wake lets the hubs that wait look again.
func (s *server) wake() {
	s.mu.Lock()
	close(s.bell)
	s.bell = make(chan struct{})
	s.mu.Unlock()
	s.kick()
}

// kick lets run look for work now.
func (s *server) kick() {
	select {
	case s.kicked <- struct{}{}:
	default:
	}
}

func (s *server) fail(w http.ResponseWriter, what string, err error) {
	s.log.Error(what, "err", err)
	http.Error(w, "something went wrong", http.StatusInternalServerError)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// auth lets in who has a login from the login App.
func (s *server) auth(next func(http.ResponseWriter, *http.Request, connect.Me)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		me, err := s.login(r.Context(), token, s.source(r))
		switch {
		case errors.Is(err, errToken):
			http.Error(w, err.Error()+". Run hagos connect", http.StatusUnauthorized)
		case errors.Is(err, errBusy):
			w.Header().Set("Retry-After", "60")
			http.Error(w, err.Error(), http.StatusTooManyRequests)
		case err != nil:
			s.log.Warn("could not check a login", "err", err)
			http.Error(w, "could not check your login with GitHub", http.StatusBadGateway)
		default:
			next(w, r, me)
		}
	}
}

var errBusy = errors.New("too many requests; try again in a minute")

func (s *server) login(ctx context.Context, token, from string) (connect.Me, error) {
	if !strings.HasPrefix(token, tokenPrefix) {
		return connect.Me{}, errToken
	}
	key := sha256.Sum256([]byte(token))
	s.mu.Lock()
	known, ok := s.logins[key]
	s.mu.Unlock()
	if ok && s.now().Before(known.until) {
		if known.me.ID == 0 {
			return connect.Me{}, errToken
		}
		return known.me, nil
	}
	// Hubs it knows get in while someone sends junk.
	if known.me.ID == 0 && !s.newLogins.allow(from) {
		return connect.Me{}, errBusy
	}

	me, err := s.gh.user(ctx, token, s.cfg.LoginClientID)
	if err != nil && !errors.Is(err, errToken) {
		return connect.Me{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.logins) >= maxLogins {
		clear(s.logins)
	}
	s.logins[key] = login{me, s.now().Add(loginAge)}
	return me, err
}

// source is who sent r: its address, or what a proxy of ours says.
func (s *server) source(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	from, err := netip.ParseAddr(host)
	if err != nil {
		return host
	}
	// The last address that is not a proxy of ours: anyone can write the
	// ones before it.
	hops := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
	for _, hop := range slices.Backward(hops) {
		if !s.trusted(from) {
			break
		}
		ip, err := netip.ParseAddr(strings.TrimSpace(hop))
		if err != nil {
			break
		}
		from = ip
	}
	from = from.Unmap()
	if from.Is6() {
		// One home or server has a whole /64.
		if p, err := from.WithZone("").Prefix(64); err == nil {
			return p.String()
		}
	}
	return from.String()
}

func (s *server) trusted(ip netip.Addr) bool {
	ip = ip.Unmap()
	return ip.IsLoopback() || slices.ContainsFunc(s.cfg.TrustedProxies, func(p netip.Prefix) bool { return p.Contains(ip) })
}

// read reads the request's JSON into v.
func read(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody)).Decode(v); err != nil {
		http.Error(w, "the request is no JSON, or too big", http.StatusBadRequest)
		return false
	}
	return true
}

var hubID = regexp.MustCompile(`^[A-Za-z0-9_-]{16,64}$`)

func readHub(w http.ResponseWriter, id string) bool {
	if !hubID.MatchString(id) {
		http.Error(w, "hub must be 16 to 64 letters and numbers", http.StatusBadRequest)
		return false
	}
	return true
}

// maxPolls is how many requests of one user may wait at once.
const maxPolls = 2 * maxHubs

// next waits for the hub's next event.
func (s *server) next(w http.ResponseWriter, r *http.Request, me connect.Me) {
	var in connect.Hub
	if !read(w, r, &in) || !readHub(w, in.Hub) {
		return
	}
	s.mu.Lock()
	full := s.polls[me.ID] >= maxPolls
	if !full {
		s.polls[me.ID]++
	}
	s.mu.Unlock()
	if full {
		w.Header().Set("Retry-After", "60")
		http.Error(w, errBusy.Error(), http.StatusTooManyRequests)
		return
	}
	defer func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.polls[me.ID]--; s.polls[me.ID] == 0 {
			delete(s.polls, me.ID)
		}
	}()

	if err := s.store.seen(r.Context(), me.ID, in.Hub, s.now()); errors.Is(err, errHubs) {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	} else if err != nil {
		s.fail(w, "next", err)
		return
	}

	timeout := time.NewTimer(s.pollWait)
	defer timeout.Stop()
	for {
		// The bell first: an event that comes after the look rings it.
		s.mu.Lock()
		bell := s.bell
		s.mu.Unlock()
		e, err := s.store.next(r.Context(), me.ID, in.Hub, s.now())
		if err != nil {
			if r.Context().Err() == nil {
				s.fail(w, "next", err)
			}
			return
		}
		if e != nil {
			t := ticket{Event: e.ID, User: me.ID, Repo: e.Repo, Node: e.Node, Thread: e.Thread, Until: s.now().Add(connect.TicketAge).Unix()}
			writeJSON(w, connect.Event{ID: e.ID, Kind: e.Kind, Repo: e.Repo, Number: e.Number, Node: e.Node, At: e.At, Ticket: t.sign(s.cfg.ticketKey())})
			return
		}
		select {
		case <-bell:
		case <-timeout.C:
			w.WriteHeader(http.StatusNoContent)
			return
		case <-r.Context().Done():
			return
		}
	}
}

func (s *server) take(w http.ResponseWriter, r *http.Request, me connect.Me) {
	var in connect.Take
	if !read(w, r, &in) || !readHub(w, in.Hub) {
		return
	}
	if err := s.store.take(r.Context(), me.ID, in.Hub, in.Event, in.Mine); err != nil {
		s.fail(w, "take", err)
		return
	}
	if !in.Mine {
		s.wake() // for the user's next hub
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) forget(w http.ResponseWriter, r *http.Request, me connect.Me) {
	var in connect.Hub
	if !read(w, r, &in) || !readHub(w, in.Hub) {
		return
	}
	if err := s.store.forget(r.Context(), me.ID, in.Hub); err != nil {
		s.fail(w, "forget", err)
		return
	}
	s.wake()
	w.WriteHeader(http.StatusNoContent)
}

// answering reads the ticket of an answer, and counts it.
func (s *server) answering(w http.ResponseWriter, signed string, me connect.Me) (ticket, bool) {
	if !s.answers.allow(me.ID) {
		w.Header().Set("Retry-After", "60")
		http.Error(w, errBusy.Error(), http.StatusTooManyRequests)
		return ticket{}, false
	}
	t, err := readTicket(s.cfg.ticketKey(), signed, me.ID, s.now())
	if err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return ticket{}, false
	}
	// The account may be off the list since.
	if owner, _, _ := strings.Cut(t.Repo, "/"); !s.cfg.serves(owner) {
		http.Error(w, errTicket.Error(), http.StatusForbidden)
		return ticket{}, false
	}
	return t, true
}

// answered tells the hub how the answer went on GitHub: 410 is not worth
// another try.
func (s *server) answered(w http.ResponseWriter, what string, err error) {
	switch {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
	case permanent(err):
		s.log.Info(what+" refused by GitHub", "err", err)
		http.Error(w, "GitHub refused it: the text is gone, or the App may not answer there", http.StatusGone)
	default:
		s.log.Warn(what, "err", err)
		http.Error(w, "GitHub did not take it; try again", http.StatusBadGateway)
	}
}

var reactions = []string{"EYES", "ROCKET", "CONFUSED"}

func (s *server) react(w http.ResponseWriter, r *http.Request, me connect.Me) {
	var in connect.React
	if !read(w, r, &in) {
		return
	}
	if !slices.Contains(reactions, in.Content) {
		http.Error(w, "no such reaction", http.StatusBadRequest)
		return
	}
	if t, ok := s.answering(w, in.Ticket, me); ok {
		s.answered(w, "react", s.gh.react(r.Context(), t.Repo, t.Node, in.Content))
	}
}

// refuse posts one of the fixed answers, each once for an event.
func (s *server) refuse(w http.ResponseWriter, r *http.Request, me connect.Me) {
	var in connect.Refuse
	if !read(w, r, &in) {
		return
	}
	if text := ourapp.Answer(in.Code); text == "" || text == ourapp.SetUp || text == ourapp.NoHub {
		http.Error(w, "no such answer", http.StatusBadRequest)
		return
	}
	t, ok := s.answering(w, in.Ticket, me)
	if !ok {
		return
	}
	may, err := s.store.maySay(r.Context(), t.Event, in.Code, s.now())
	if err != nil {
		s.fail(w, "refuse", err)
		return
	}
	if !may {
		w.WriteHeader(http.StatusNoContent) // it is there already
		return
	}
	// A hub that hangs up must not leave it half done.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 20*time.Second)
	defer cancel()
	err = s.gh.answer(ctx, t.Repo, t.Thread, in.Code)
	if err != nil {
		if err := s.store.unsay(ctx, t.Event, in.Code); err != nil {
			s.log.Error("refuse", "err", err)
		}
	}
	s.answered(w, "refuse", err)
}

// repos says which of the repos the App reaches. One the user can't read is
// left out like one without the App, so nobody learns of it.
func (s *server) repos(w http.ResponseWriter, r *http.Request, me connect.Me) {
	var in connect.Repos
	if !read(w, r, &in) {
		return
	}
	if len(in.Repos) > connect.MaxRepos {
		http.Error(w, "too many repos in one question", http.StatusBadRequest)
		return
	}
	if !s.questions.allow(me.ID) {
		w.Header().Set("Retry-After", "60")
		http.Error(w, errBusy.Error(), http.StatusTooManyRequests)
		return
	}

	reached := make([]bool, len(in.Repos))
	errs := make([]error, len(in.Repos))
	var wg sync.WaitGroup
	at := make(chan struct{}, 8)
	for i, repo := range in.Repos {
		owner, _, _ := strings.Cut(repo, "/")
		if !repoName.MatchString(repo) || !s.cfg.serves(owner) {
			continue
		}
		wg.Go(func() {
			at <- struct{}{}
			defer func() { <-at }()
			access, err := s.gh.access(r.Context(), repo, me.Login)
			reached[i] = err == nil && access != "none" && access != ""
			if err != nil && !permanent(err) {
				errs[i] = err
			}
		})
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		s.log.Warn("repos", "err", err)
		// A repo where the App is suspended is only not reached.
		if _, lost := errors.AsType[*url.Error](err); lost || status(err) != 0 {
			http.Error(w, "GitHub does not answer about all of them; try again", http.StatusBadGateway)
			return
		}
	}

	out := connect.Repos{Repos: []string{}}
	for i, repo := range in.Repos {
		if reached[i] {
			out.Repos = append(out.Repos, repo)
		}
	}
	writeJSON(w, out)
}

// limiter counts events in a stretch of time, by source and in all.
type limiter[K comparable] struct {
	each, all int // all 0 is no limit
	every     time.Duration
	now       func() time.Time

	mu    sync.Mutex
	start time.Time
	n     int
	by    map[K]int
}

func newLimiter[K comparable](each, all int, every time.Duration, now func() time.Time) *limiter[K] {
	return &limiter[K]{each: each, all: all, every: every, now: now}
}

func (l *limiter[K]) allow(from K) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if now := l.now(); l.by == nil || now.Sub(l.start) >= l.every {
		l.start, l.n, l.by = now, 0, map[K]int{}
	}
	if l.by[from] >= l.each || l.all > 0 && l.n >= l.all {
		return false
	}
	l.n++
	l.by[from]++
	return true
}
