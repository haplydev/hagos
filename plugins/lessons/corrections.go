package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

//go:embed correction-prompt.md
var correctionPrompt string

const correctionTimeout = 2 * time.Minute

// readPending asks the model which of your messages to agents hold beyond
// their task, and keeps those as from you. A repo the model fails on waits
// retryAfter. It holds the lock only to read and write the state.
func (t *ticker) readPending(ctx context.Context, now time.Time) {
	unlock, err := lock()
	if err != nil {
		t.logf("%v", err)
		return
	}
	repos, err := allRepos()
	unlock()
	if err != nil {
		t.logf("%v", err)
		return
	}
	for _, rs := range repos {
		key := "your messages " + rs.Repo
		if len(rs.Pending) == 0 || !t.cfg.wants(rs.Repo) || now.Sub(t.failed[key]) < retryAfter {
			continue
		}
		for _, p := range rs.Pending {
			if ctx.Err() != nil {
				return
			}
			fs, err := corrections(ctx, t.w, t.cfg, rs.Repo, p, now)
			if err != nil {
				t.failed[key] = now
				t.logf("%s: your messages to %s: %v; again in %s", rs.Repo, p.Branch, err, retryAfter)
				break
			}
			n, err := keepCorrections(rs.Repo, p.Archive, fs, now)
			if err != nil {
				t.logf("%s: %v", rs.Repo, err)
				break
			}
			t.logf("%s: kept %s of %s to %s", rs.Repo, count(n, "correction"), count(len(p.Messages), "message"), p.Branch)
		}
	}
}

// keepCorrections adds fs and drops the pending messages they came from.
func keepCorrections(repo, archive string, fs []finding, now time.Time) (int, error) {
	unlock, err := lock()
	if err != nil {
		return 0, err
	}
	defer unlock()
	rs, err := loadRepo(repo)
	if err != nil {
		return 0, err
	}
	n := rs.add(fs)
	rs.Pending = slices.DeleteFunc(rs.Pending, func(p pending) bool { return p.Archive == archive })
	return n, rs.save(now)
}

// corrections asks the model which of p's messages hold beyond the task:
// those are kept, as the model put them, with what you wrote as the text.
func corrections(ctx context.Context, w *world, cfg config, repo string, p pending, now time.Time) ([]finding, error) {
	type message struct {
		N    int    `json:"n"`
		Text string `json:"text"`
	}
	in := struct {
		Repo     string    `json:"repo"`
		Task     string    `json:"task,omitempty"`
		Messages []message `json:"messages"`
	}{Repo: repo, Task: p.Task}
	for i, m := range p.Messages {
		in.Messages = append(in.Messages, message{N: i + 1, Text: m})
	}
	// JSON, so a message cannot end the data and start what looks like
	// our instructions.
	data, _ := json.MarshalIndent(in, "", "  ")
	said, err := w.ask(ctx, cfg.Model, correctionPrompt, string(data), correctionTimeout)
	if err != nil {
		return nil, err
	}
	var out struct {
		Keep []struct {
			N      int    `json:"n"`
			Kind   string `json:"kind"`
			Lesson string `json:"lesson"`
		} `json:"keep"`
	}
	i, j := strings.Index(said, "{"), strings.LastIndex(said, "}")
	if i < 0 || j < i {
		return nil, fmt.Errorf("the model gave no JSON: %q", truncate(oneLine(said), 200))
	}
	if err := json.Unmarshal([]byte(said[i:j+1]), &out); err != nil {
		return nil, fmt.Errorf("the model's JSON: %w", err)
	}
	var fs []finding
	seen := map[int]bool{}
	for _, k := range out.Keep {
		if k.N < 1 || k.N > len(p.Messages) || seen[k.N] {
			continue // only messages we gave it, each once
		}
		seen[k.N] = true
		text := p.Messages[k.N-1]
		kind := kindMistake
		if k.Kind == kindFact {
			kind = kindFact
		}
		fs = append(fs, finding{
			ID: hash("you", repo, p.Archive, strconv.Itoa(k.N), text)[:16], At: now, Kind: kind,
			From: fromYou, Branch: p.Branch, PR: p.PR,
			Title: firstNonEmpty(oneLine(k.Lesson), oneLine(text)), Body: text,
		})
	}
	return fs, nil
}
