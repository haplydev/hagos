package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// world is what the plugin reads outside itself: the Sentry CLI and
// agentctl. Tests replace run and now.
type world struct {
	run func(ctx context.Context, name string, args ...string) (string, error)
	now func() time.Time
}

func newWorld() *world { return &world{run: execRun, now: time.Now} }

// callTimeout is how long one call may take.
const callTimeout = 60 * time.Second

// execRun runs a program and gives its stdout, or an error that says why.
func execRun(ctx context.Context, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	// The Sentry CLI keeps GET answers in a cache, and each round must see
	// what Sentry has now. It also looks for updates now and then.
	cmd.Env = append(os.Environ(), "SENTRY_NO_CACHE=1", "SENTRY_CLI_NO_UPDATE_CHECK=1", "NO_COLOR=1")
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return out.String(), fmt.Errorf("%s %s: %s", name, firstWord(args), why(out.String(), errb.String(), err))
	}
	return out.String(), nil
}

// why is the reason a call failed. sentry api prints Sentry's answer
// ({"detail": "..."}) on stdout, and warnings (about TLS, say) first on
// stderr, so the last line there says more than the first.
func why(stdout, stderr string, err error) string {
	var body struct {
		Detail string `json:"detail"`
	}
	if json.Unmarshal([]byte(stdout), &body) == nil && body.Detail != "" {
		return oneLine(body.Detail)
	}
	lines := strings.Split(strings.TrimSpace(stderr), "\n")
	if last := strings.TrimSpace(lines[len(lines)-1]); last != "" {
		return oneLine(last)
	}
	return err.Error()
}

// oneLine puts other people's text on one line, with no control
// characters: check prints it in a terminal, and ESC could carry escape
// sequences.
func oneLine(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	return shorten(strings.Join(strings.Fields(s), " "), 300)
}

func firstWord(args []string) string {
	if len(args) == 0 {
		return ""
	}
	return args[0]
}

// agentctl is the agentctl that runs this plugin.
func agentctl() string {
	if a := os.Getenv("AGENTCTL"); a != "" {
		return a
	}
	return "agentctl"
}

// repos is the names of the repos agentctl knows.
func (w *world) repos(ctx context.Context) ([]string, error) {
	out, err := w.run(ctx, agentctl(), "repos", "-o", "json")
	if err != nil {
		return nil, err
	}
	var r struct {
		Repos []struct {
			Name string `json:"name"`
		} `json:"repos"`
	}
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		return nil, fmt.Errorf("agentctl repos -o json: %w (is agentctl older than this plugin? make install)", err)
	}
	var names []string
	for _, x := range r.Repos {
		names = append(names, x.Name)
	}
	return names, nil
}

// issue is one Sentry issue, as the organization's issue search gives it.
type issue struct {
	ID        string                `json:"id"`
	ShortID   string                `json:"shortId"`
	Title     string                `json:"title"`
	Count     flexInt               `json:"count"` // events in the period asked for (statsPeriod)
	Substatus string                `json:"substatus"`
	Permalink string                `json:"permalink"`
	Project   struct{ Slug string } `json:"project"`
	// Lifetime is the issue over all time. The fields above are cut to
	// the period asked for: firstSeen there is the first event in it.
	Lifetime *struct {
		FirstSeen string `json:"firstSeen"`
	} `json:"lifetime"`
}

// firstSeen is when Sentry saw the issue the first time, if it says.
func (is issue) firstSeen() (time.Time, bool) {
	if is.Lifetime == nil {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339Nano, is.Lifetime.FirstSeen)
	return t, err == nil
}

// flexInt is a number Sentry gives as a string ("count": "12"), or as a
// number.
type flexInt int

func (n *flexInt) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	if s == "" || s == "null" {
		*n = 0
		return nil
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return fmt.Errorf("count %s is no number", b)
	}
	*n = flexInt(min(v, 1<<31-1))
	return nil
}

// period is the window of the search, and of the event count. Sentry calls
// an issue new for 7 days after it was first seen, and regressed for 7 days
// after it came back, so the count is the events of the news.
const period = "7d"

// searchLimit is the most issues one search gives. Sentry allows 100.
const searchLimit = 100

// issues searches org for unresolved issues that are kind ("new" or
// "regressed") in the projects, the most events first.
func (w *world) issues(ctx context.Context, cli, org, kind string, projects []project, limit int) ([]issue, error) {
	var slugs []string
	for _, p := range projects {
		slugs = append(slugs, p.Slug)
	}
	q := url.Values{}
	q.Set("query", fmt.Sprintf("is:unresolved is:%s project:[%s]", kind, strings.Join(slugs, ", ")))
	q.Set("statsPeriod", period)
	q.Set("sort", "freq")
	q.Set("limit", strconv.Itoa(limit))
	out, err := w.run(ctx, cli, "api", "organizations/"+org+"/issues/?"+q.Encode())
	if err != nil {
		return nil, err
	}
	var list []issue
	if err := json.Unmarshal([]byte(out), &list); err != nil {
		return nil, fmt.Errorf("sentry api organizations/%s/issues/: %w", org, err)
	}
	return list, nil
}
