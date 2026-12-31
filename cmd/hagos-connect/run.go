package main

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/haplydev/hagos/internal/ourapp"
)

const (
	sweepEvery     = time.Minute
	redeliverEvery = 5 * time.Minute
	// deliveriesKept is how long GitHub lets us ask for a webhook again.
	deliveriesKept = 3 * 24 * time.Hour
	// maxDeliveries is how often one webhook is sent before Connect gives up.
	maxDeliveries = 6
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
		// Strangers get no answer: anyone can comment on a public repo.
		may, err := s.gh.mayWrite(ctx, e.Repo, e.User)
		switch {
		case err != nil:
			err = s.tryLater(ctx, e, err)
		case may:
			err = s.store.sendSetUp(ctx, e, now)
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
		if err := s.say(ctx, e); err != nil {
			return err
		}
	}
	return nil
}

// say posts Connect's own answer to the event.
func (s *server) say(ctx context.Context, e *event) error {
	if e.Say != ourapp.Code(ourapp.SetUp) {
		if err := s.gh.react(ctx, e.Repo, e.Node, "CONFUSED"); err != nil {
			return s.tryLater(ctx, e, err)
		}
	}
	if err := s.gh.answer(ctx, e.Repo, e.Thread, e.Say); err != nil {
		return s.tryLater(ctx, e, err)
	}
	s.log.Info("answered", "id", e.ID, "code", e.Say)
	return s.store.done(ctx, e.ID)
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

// redeliver asks GitHub to send the webhooks since then again that did not
// get through: it does not do that by itself.
func (s *server) redeliver(ctx context.Context, since time.Time) error {
	all, err := s.gh.app.Deliveries(ctx, since)
	if err != nil {
		return err
	}
	ok, tries := map[string]bool{}, map[string]int{}
	for _, d := range all {
		ok[d.GUID] = ok[d.GUID] || d.OK()
		tries[d.GUID]++
	}
	var errs []error
	for _, d := range all { // the newest try of each comes first
		if ok[d.GUID] || tries[d.GUID] >= maxDeliveries {
			continue
		}
		ok[d.GUID] = true // asked for now
		s.log.Info("asking for a webhook again", "delivery", d.GUID, "status", d.Status)
		if err := s.gh.app.Redeliver(ctx, d.ID); err != nil && !permanent(err) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
