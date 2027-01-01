package main

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/haplydev/hagos/internal/connect"
	"github.com/haplydev/hagos/internal/mention"
	"github.com/haplydev/hagos/internal/ourapp"
)

const (
	// GitHub sends at most 25 MB, but what we take is far below this.
	maxWebhookBytes = 2 << 20
	// Anyone can send to /webhook, and the signature is known only after the
	// body. So few bodies are read at once, fewer from one address, and each
	// must come in time. GitHub's that are refused come again (redeliver).
	maxWebhookReads = 64
	maxReadsFrom    = 8
	webhookReadTime = 10 * time.Second
	// maxPerHour is how many events one installation may make in an hour.
	maxPerHour = 200
	// maxPerPerson is how many of them one person may make: anyone can
	// comment on a public repo, and must not use up the hour of the others.
	maxPerPerson = 40
	// label on an issue is a request too: an App can't be assigned.
	label = "hagos"
)

type account struct {
	ID    int64  `json:"id"`
	Login string `json:"login"`
	Type  string `json:"type"` // User, Bot, Organization
}

// post is a text people write.
type post struct {
	Node string   `json:"node_id"`
	Body string   `json:"body"`
	User *account `json:"user"`
}

type payload struct {
	Action       string `json:"action"`
	Installation struct {
		ID int64 `json:"id"`
	} `json:"installation"`
	Repo struct {
		ID       int64   `json:"id"`
		FullName string  `json:"full_name"`
		Owner    account `json:"owner"`
	} `json:"repository"`
	Sender account `json:"sender"`
	Issue  *struct {
		post
		Number int `json:"number"`
	} `json:"issue"`
	PR *struct {
		Node   string `json:"node_id"`
		Number int    `json:"number"`
	} `json:"pull_request"`
	Comment *post `json:"comment"`
	Review  *post `json:"review"`
	Label   *struct {
		Name string `json:"name"`
	} `json:"label"`
}

// webhook takes what GitHub sends. The body has people's text, so it is
// never stored or logged.
func (s *server) webhook(w http.ResponseWriter, r *http.Request) {
	body, busy, err := s.webhookBody(w, r)
	if busy {
		http.Error(w, "busy", http.StatusServiceUnavailable)
		return
	}
	if err != nil {
		http.Error(w, "the body is too big or too slow", http.StatusRequestEntityTooLarge)
		return
	}
	if !signed(body, r.Header.Get("X-Hub-Signature-256"), s.cfg.secret) {
		s.log.Warn("webhook with a wrong signature", "from", s.source(r))
		http.Error(w, "wrong signature", http.StatusUnauthorized)
		return
	}
	var p payload
	if err := json.Unmarshal(body, &p); err != nil {
		http.Error(w, "no JSON", http.StatusBadRequest)
		return
	}

	kind, delivery := r.Header.Get("X-GitHub-Event"), r.Header.Get("X-GitHub-Delivery")
	switch kind {
	case "installation":
		s.gh.installed.accounts.expire()
		s.gh.installed.forget(p.Installation.ID)
	case "installation_repositories":
		s.gh.installed.forget(p.Installation.ID)
	}
	if kind == "installation" && p.Action == "deleted" {
		if err := s.store.uninstalled(r.Context(), p.Installation.ID); err != nil {
			s.fail(w, "webhook", err)
			return
		}
		s.log.Info("uninstalled", "installation", p.Installation.ID)
	}
	if e := s.eventIn(kind, delivery, &p); e != nil {
		if err := s.keep(r.Context(), e); err != nil {
			s.fail(w, "webhook", err)
			return
		}
	}
	w.WriteHeader(http.StatusAccepted)
}

// webhookBody reads the body, unless too many are read already (busy).
func (s *server) webhookBody(w http.ResponseWriter, r *http.Request) (body []byte, busy bool, err error) {
	from := s.source(r)
	s.mu.Lock()
	busy = s.reads >= maxWebhookReads || s.readsFrom[from] >= maxReadsFrom
	if !busy {
		s.reads++
		s.readsFrom[from]++
	}
	s.mu.Unlock()
	if busy {
		return nil, true, nil
	}
	defer func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.reads--
		if s.readsFrom[from]--; s.readsFrom[from] == 0 {
			delete(s.readsFrom, from)
		}
	}()

	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(webhookReadTime))
	body, err = io.ReadAll(http.MaxBytesReader(w, r.Body, maxWebhookBytes))
	return body, false, err
}

// keep stores the event, and wakes the person's hubs that wait for one.
func (s *server) keep(ctx context.Context, e *event) error {
	if !s.perPerson.allow(e.User) {
		s.log.Warn("too many events from a person; dropped", "user", e.User, "installation", e.Installation)
		return nil
	}
	if !s.perInstallation.allow(e.Installation) {
		s.log.Warn("too many events from an installation; dropped", "installation", e.Installation)
		return nil
	}
	added, err := s.store.add(ctx, e)
	if err != nil {
		return err
	}
	s.log.Info("event", "id", e.ID, "kind", e.Kind, "installation", e.Installation, "user", e.User, "new", added)
	if added {
		s.wake(e.User)
	}
	return nil
}

// eventIn gives the event in a webhook, or nil when nobody asks the bot
// anything there. The bot's hub looks again, with the same rules.
func (s *server) eventIn(name, delivery string, p *payload) *event {
	if p.Sender.Type != "User" || p.Sender.ID <= 0 || p.Installation.ID <= 0 || p.Repo.ID <= 0 || !s.cfg.serves(p.Repo.Owner.Login) {
		return nil
	}
	e := &event{ID: rand.Text(), place: place{p.Installation.ID, p.Repo.ID}, Repo: p.Repo.FullName, User: p.Sender.ID, At: s.now().UTC().Truncate(time.Second)}
	if p.Issue != nil {
		e.Number, e.Thread = p.Issue.Number, p.Issue.Node
	} else if p.PR != nil {
		e.Number, e.Thread = p.PR.Number, p.PR.Node
	}

	var said *post
	switch name + " " + p.Action {
	case "issues labeled":
		if p.Issue == nil || p.Label == nil || !strings.EqualFold(p.Label.Name, label) || delivery == "" {
			return nil
		}
		// A label has no ID of its own. The delivery is the same when
		// GitHub sends it again.
		e.Kind, e.Node, e.What = connect.Label, p.Issue.Node, "label "+delivery
	case "issues opened", "issues edited":
		if p.Issue == nil {
			return nil
		}
		e.Kind, said = connect.Issue, &p.Issue.post
	case "issue_comment created", "issue_comment edited":
		e.Kind, said = connect.Comment, p.Comment
	case "pull_request_review submitted", "pull_request_review edited":
		e.Kind, said = connect.Review, p.Review
	case "pull_request_review_comment created", "pull_request_review_comment edited":
		e.Kind, said = connect.ReviewComment, p.Comment
	default:
		return nil
	}

	if e.Kind != connect.Label {
		// Not when someone edits another person's text: whose request is it?
		if said == nil || said.User == nil || said.User.ID != p.Sender.ID || strings.Contains(said.Body, ourapp.ReplyMark) {
			return nil
		}
		if _, ok := mention.In(said.Body, s.cfg.App.Slug); !ok {
			return nil
		}
		// One event for a text, also when it is edited later.
		e.Node, e.What = said.Node, said.Node
	}
	if e.Number <= 0 || e.Node == "" || e.Thread == "" || !repoName.MatchString(e.Repo) {
		return nil
	}
	return e
}

var repoName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9._-]+$`)

// signed checks GitHub's HMAC of the body.
func signed(body []byte, header string, secret []byte) bool {
	sig, ok := strings.CutPrefix(header, "sha256=")
	got, err := hex.DecodeString(sig)
	if !ok || err != nil {
		return false
	}
	mac := hmac.New(sha256.New, secret)
	mac.Write(body)
	return hmac.Equal(got, mac.Sum(nil))
}
