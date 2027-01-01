package main

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/haplydev/hagos/internal/githubapp"
	"github.com/haplydev/hagos/internal/ourapp"
)

const (
	sweepEvery     = time.Minute
	redeliverEvery = 5 * time.Minute
	// deliveriesKept is how long GitHub lets us ask for a webhook again.
	deliveriesKept = 3 * 24 * time.Hour
	// maxDeliveries is how often one webhook is sent before Connect gives
	// up: about 42 hours, as it waits longer each time.
	maxDeliveries = 10
	// maxTries is how often it tries to post an answer: about 17 hours.
	maxTries = 10
	// readyAge is how old run's last good round may be for /readyz.
	readyAge = 20 * time.Minute
)

// run does what no request does, until ctx ends: it answers events that no
// hub takes, forgets old things, and asks GitHub for webhooks that failed.
func (s *server) run(ctx context.Context) {
	tick := time.NewTicker(sweepEvery)
	defer tick.Stop()
	since, next := s.now().Add(-deliveriesKept), time.Time{} // of the look at the webhooks
	for {
		err := s.sweep(ctx)
		if now := s.now(); err == nil && !now.Before(next) {
			next = now.Add(sweepEvery)
			if err = s.redeliver(ctx, since); err == nil {
				// An hour is time for all the tries of one webhook.
				since, next = now.Add(-time.Hour), now.Add(redeliverEvery)
			}
		}
		switch {
		case ctx.Err() != nil:
			return
		case err != nil:
			s.log.Error("round failed", "err", err)
		default:
			s.mu.Lock()
			s.ready = s.now()
			s.mu.Unlock()
		}

		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-s.kicked:
		}
	}
}

// readyz is for an uptime monitor: it fails when webhooks can't be checked
// or the database does not work.
func (s *server) readyz(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	ready := s.ready
	s.mu.Unlock()
	if s.now().Sub(ready) > readyAge {
		http.Error(w, "the last good round is too long ago; see the log", http.StatusServiceUnavailable)
		return
	}
	_, _ = w.Write([]byte("ok\n"))
}

// sweep answers the events that no hub will. An error is about the store;
// one from GitHub only makes the event wait.
func (s *server) sweep(ctx context.Context) error {
	now := s.now()
	if err := s.store.clean(ctx, now); err != nil {
		return err
	}

	strays, err := s.store.strays(ctx, now)
	if err != nil {
		return err
	}
	for _, e := range strays {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		asking, cancel := context.WithTimeout(ctx, s.postTime)
		may, err := s.gh.mayWrite(asking, e.place, e.User)
		cancel()
		switch {
		case err != nil:
			err = s.tryLater(ctx, e, err)
		case may:
			err = s.store.sendSetUp(ctx, e)
		default:
			err = s.store.done(ctx, e.ID)
		}
		if err != nil {
			return err
		}
	}

	all, err := s.store.toSay(ctx, now)
	if err != nil {
		return err
	}
	for _, e := range all {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := s.say(ctx, e); err != nil {
			return err
		}
	}
	return nil
}

// say posts Connect's own answer to the event. A stop in the middle does not
// cut it off: GitHub would have the comment, and we would not know.
func (s *server) say(ctx context.Context, e *event) error {
	keep := context.WithoutCancel(ctx) // for the store
	setUp := e.Say == ourapp.Code(ourapp.SetUp)
	if setUp {
		if had, err := s.store.hadSetUp(ctx, e); err != nil {
			return err
		} else if had {
			return s.store.done(keep, e.ID)
		}
	}

	said, err := s.post(keep, e, !setUp)
	if err != nil {
		return s.tryLater(ctx, e, err)
	}
	if said {
		s.log.Info("answered", "id", e.ID, "code", e.Say)
	}
	if said && setUp {
		if err := s.store.gotSetUp(keep, e, s.now()); err != nil {
			return err
		}
	}
	return s.store.done(keep, e.ID)
}

// post answers the event on GitHub. said is false for strangers: they get no
// answer, also when they have a hub. refused also gives it a 😕.
func (s *server) post(ctx context.Context, e *event, refused bool) (said bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, s.postTime)
	defer cancel()

	if may, err := s.gh.mayWrite(ctx, e.place, e.User); !may || err != nil {
		return false, err
	}
	if refused {
		if err := s.gh.react(ctx, e.place, e.Node, "CONFUSED"); err != nil {
			return false, err
		}
	}
	return true, s.gh.answer(ctx, e.place, e.Thread, e.Say, e.At)
}

// tryLater lets the event wait after an error from GitHub, longer each
// time, or gives up.
func (s *server) tryLater(ctx context.Context, e *event, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if permanent(err) || e.Tries+1 >= maxTries {
		s.log.Warn("gave up an answer", "id", e.ID, "code", e.Say, "installation", e.Installation, "err", err)
		return s.store.done(ctx, e.ID)
	}
	s.log.Warn("an answer waits", "id", e.ID, "code", e.Say, "err", err)
	return s.store.later(ctx, e.ID, s.now().Add(time.Minute<<e.Tries))
}

// retry is a webhook that did not get through.
type retry struct {
	id    int64     // of one of the times it was sent
	at    time.Time // the first of them we know
	tries int
	next  time.Time
}

func (r *retry) wait() time.Duration { return redeliverEvery << min(r.tries-1, maxDeliveries) }

// redeliver asks GitHub to send the webhooks that did not get through again:
// it does not do that by itself. since is from when it looks for new ones.
func (s *server) redeliver(ctx context.Context, since time.Time) error {
	all, err := s.gh.app.Deliveries(ctx, since)
	if err != nil {
		return err
	}
	ok, sent := map[string]bool{}, map[string][]githubapp.Delivery{} // newest first
	for _, d := range all {
		ok[d.GUID] = ok[d.GUID] || d.OK()
		sent[d.GUID] = append(sent[d.GUID], d)
	}
	for guid, tries := range sent {
		if s.failed[guid] == nil && !ok[guid] {
			r := &retry{id: tries[0].ID, at: tries[len(tries)-1].At, tries: len(tries)}
			r.next = tries[0].At.Add(r.wait())
			s.failed[guid] = r
		}
	}

	var errs []error
	now := s.now()
	for guid, r := range s.failed {
		if ok[guid] || now.Sub(r.at) > deliveriesKept {
			delete(s.failed, guid)
			continue
		}
		if r.tries >= maxDeliveries || now.Before(r.next) {
			continue
		}
		s.log.Info("asking for a webhook again", "delivery", guid, "tries", r.tries)
		if err := s.gh.app.Redeliver(ctx, r.id); err != nil && !permanent(err) {
			errs = append(errs, err) // the next round asks again
			continue
		}
		r.tries++
		r.next = now.Add(r.wait())
	}
	return errors.Join(errs...)
}
