package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/git"
)

// Jobs GitHub Actions did not start. When the payment of an account failed or
// its spending limit is reached, GitHub starts no jobs in its private repos,
// and shows each as a failed check. No agent can fix that, and it says
// nothing of the code. So such a check does not count as failed
// (failedChecks), and you are told once for the account. When jobs start
// again, rerunLost runs the lost checks again.

// notStartedText starts the annotation GitHub puts on such a job, as in "The
// job was not started because recent account payments have failed or your
// spending limit needs to be increased."
const notStartedText = "The job was not started"

// actionsApp is GitHub Actions among the apps that make checks.
const actionsApp = "github-actions"

// jobLook is what GitHub said of a failed job.
type jobLook struct {
	why string // why it did not start, or ""

	// noSteps: it ran nothing, also when GitHub does not say why. When one job
	// of a run is started again, GitHub copies the others without the reason.
	noSteps bool
}

// jobLooks keeps the looks by the check's ID. A rerun gets a new ID, so an
// answer holds.
var jobLooks = struct {
	sync.Mutex
	seen map[string]jobLook
}{seen: map[string]jobLook{}}

// jobLooksMax bounds jobLooks: the watch runs for weeks.
const jobLooksMax = 1000

const jobsQuery = `query($ids: [ID!]!) {
  nodes(ids: $ids) { ... on CheckRun { id steps(first: 1) { totalCount } annotations(first: 5) { nodes { message } } } }
}`

// markNotStarted asks GitHub about the PR's failed jobs, and notes the ones it
// did not start. It asks once for each job. The PR's own query does not ask
// this, as it costs more for a PR with many checks.
func markNotStarted(dir string, pr *ghPullFeedback) error {
	if len(pr.Commits.Nodes) == 0 {
		return nil
	}
	return markJobs(dir, pr.Commits.Nodes[0].Commit.Rollup.Contexts.Nodes)
}

// markJobs is markNotStarted for checks, which it changes in place.
func markJobs(dir string, checks []ghCheck) error {
	looks := map[string]jobLook{}
	var ask []string
	jobLooks.Lock()
	for _, c := range checks {
		if !c.failedJob() {
			continue
		}
		if look, known := jobLooks.seen[c.ID]; known {
			looks[c.ID] = look
		} else {
			ask = append(ask, c.ID)
		}
	}
	jobLooks.Unlock() // not while GitHub answers: the phone's Merge button asks too

	for ids := range slices.Chunk(ask, 100) { // the most GitHub takes
		if err := lookAtJobs(dir, ids, looks); err != nil {
			return fmt.Errorf("why the checks failed: %w", err)
		}
	}

	jobLooks.Lock()
	defer jobLooks.Unlock()
	if len(jobLooks.seen) > jobLooksMax {
		clear(jobLooks.seen)
	}
	maps.Copy(jobLooks.seen, looks)
	for i, c := range checks {
		checks[i].notStarted, checks[i].noSteps = looks[c.ID].why, looks[c.ID].noSteps
	}
	return nil
}

// failedJob tells whether c is a failed job of GitHub Actions.
func (c ghCheck) failedJob() bool {
	return c.ID != "" && c.Conclusion == "FAILURE" && c.Suite.App.Slug == actionsApp
}

// lookAtJobs puts what GitHub says of the jobs in looks.
func lookAtJobs(dir string, ids []string, looks map[string]jobLook) error {
	args := []string{"api", "graphql", "-f", "query=" + jobsQuery}
	for _, id := range ids {
		args = append(args, "-f", "ids[]="+id)
	}
	out, ghErr := ghOutput(dir, args...)

	var res struct {
		Data struct {
			Nodes []struct {
				ID    string `json:"id"`
				Steps struct {
					Total int `json:"totalCount"`
				} `json:"steps"`
				Annotations struct {
					Nodes []struct {
						Message string `json:"message"`
					} `json:"nodes"`
				} `json:"annotations"`
			} `json:"nodes"`
		} `json:"data"`
	}
	// An answer can come with an error, as for a token that may not read
	// annotations. Then those jobs count as failed, and the PR's comments
	// still reach the agent. With no answer the watch tries again.
	err := json.Unmarshal(out, &res)
	if ghErr != nil && (err != nil || res.Data.Nodes == nil) {
		return errors.New(git.GHError(ghErr))
	}
	if err != nil {
		return err
	}

	for _, id := range ids {
		looks[id] = jobLook{} // also one GitHub gives no answer for
	}
	for _, n := range res.Data.Nodes {
		if n.ID == "" {
			continue
		}
		look := jobLook{noSteps: n.Steps.Total == 0}
		for _, a := range n.Annotations.Nodes {
			// A job that ran has steps, and can write any annotation.
			if n.Steps.Total == 0 && strings.HasPrefix(a.Message, notStartedText) {
				look.why = config.Truncate(oneLine(termSafe(a.Message)), 300)
				break
			}
		}
		looks[n.ID] = look
	}
	return nil
}

// notStarted are the checks of the PR's last commit that GitHub did not start.
func (p *ghPullFeedback) notStarted() []ghCheck {
	if len(p.Commits.Nodes) == 0 {
		return nil
	}
	var out []ghCheck
	for _, c := range p.Commits.Nodes[0].Commit.Rollup.Contexts.Nodes {
		if c.notStarted != "" {
			out = append(out, c)
		}
	}
	return out
}

// onlyNotStarted tells whether the checks GitHub did not start are all that
// is wrong with the PR's checks. The other jobs of a matrix are cancelled when
// one of them does not start.
func (p *ghPullFeedback) onlyNotStarted() bool {
	if len(p.notStarted()) == 0 {
		return false
	}
	return !slices.ContainsFunc(p.Commits.Nodes[0].Commit.Rollup.Contexts.Nodes, func(c ghCheck) bool {
		return c.notStarted == "" && !c.passed() && c.Conclusion != "SKIPPED" && c.Conclusion != "CANCELLED"
	})
}

// --- telling you ---

// jobAccount is what the watch saw of the jobs of one GitHub account.
type jobAccount struct {
	Told       string    `json:"told,omitempty"` // the reason you were told; "" when jobs start again
	NotStarted time.Time `json:"not_started"`    // the newest job that did not start
	Started    time.Time `json:"started,omitzero"`
	// Repos have had a job that did not start. Only their jobs count in
	// Started: those of public repos start also when the account is stopped.
	Repos []string `json:"repos"`
	// Paths are the main checkouts of Repos. Their origin can have an older
	// name than GitHub gives. A file from an older Hagos has none.
	Paths map[string]string `json:"paths,omitempty"`

	// What rerunLost keeps: whether runs are lost, the one it runs again now,
	// the ones it has run again, and the ones it could not (what each is, by
	// its ID). Next is when it goes on, when it has to wait.
	Lost  bool             `json:"lost,omitempty"`
	Try   *lostRun         `json:"try,omitempty"`
	Reran []lostRun        `json:"reran,omitempty"`
	Skip  map[int64]string `json:"skip,omitempty"`
	Next  time.Time        `json:"next,omitzero"`
}

func (j jobAccount) stopped() bool { return j.NotStarted.After(j.Started) }

// didNotStart notes a job GitHub did not start, and tells whether you should
// hear of it. Only a job newer than all before it can be news. Two PRs
// with different reasons would else take turns, at every look.
func (j *jobAccount) didNotStart(when time.Time, reason string) (changed, tell bool) {
	if !when.After(j.NotStarted) {
		return false, false
	}

	j.NotStarted = when
	if !j.stopped() {
		return true, false
	}

	j.Lost = true
	tell = j.Told != reason
	j.Told = reason
	return true, tell
}

// didStart notes a job that started. When it is the first one since
// the account was stopped, rerunLost can go on right away.
func (j *jobAccount) didStart(when time.Time) (changed bool) {
	if !when.After(j.Started) {
		return false
	}

	was := j.stopped()
	j.Started = when
	if j.stopped() {
		return true
	}

	j.Told = ""
	if was {
		j.Lost, j.Next = true, time.Time{} // Lost is not in a file from an older Hagos
	}
	return true
}

// jobsKeep is how long a job that did not start counts. After that the PR is
// old, and says nothing of the account now.
const jobsKeep = 14 * 24 * time.Hour

func jobsFile() string { return filepath.Join(config.StateDir(), "jobs-not-started.json") }

func loadJobAccounts() (map[string]jobAccount, error) {
	all := map[string]jobAccount{}
	data, err := os.ReadFile(jobsFile())
	if errors.Is(err, fs.ErrNotExist) {
		return all, nil
	}
	if err == nil {
		err = json.Unmarshal(data, &all)
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w (delete it to start again)", config.Tilde(jobsFile()), err)
	}
	return all, nil
}

// saveJobAccounts writes all, or removes the file when there is nothing left.
func saveJobAccounts(all map[string]jobAccount) error {
	if len(all) == 0 {
		if err := os.Remove(jobsFile()); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}

	if err := os.MkdirAll(config.StateDir(), 0o700); err != nil {
		return err
	}
	data, err := json.Marshal(all)
	if err != nil {
		return err
	}
	return config.WriteFileAtomic(jobsFile(), data, 0o600)
}

// dropOldAccounts takes out the accounts whose last job that did not start is
// too old, and tells whether there were any.
func dropOldAccounts(all map[string]jobAccount, now time.Time) bool {
	n := len(all)
	maps.DeleteFunc(all, func(_ string, j jobAccount) bool { return now.Sub(j.NotStarted) > jobsKeep })
	return len(all) != n
}

// tellNotStarted tells you when GitHub does not start the jobs of the PR's
// account: once for the account and reason, until its jobs start again. Only
// the watch calls it, under feedbackRunning, which also guards the file.
func (a *app) tellNotStarted(prURL string, pull *ghPullFeedback, primary, worktree string) error {
	m := prURLPath.FindStringSubmatch(prURL)
	if m == nil || len(pull.Commits.Nodes) == 0 {
		return nil
	}
	owner, slug := m[1], m[1]+"/"+m[2]

	all, err := loadJobAccounts()
	if err != nil {
		return err
	}
	now := time.Now()
	changed := dropOldAccounts(all, now)

	// The newest job of this commit that started, and that did not. The
	// newest one says why.
	var started, notStarted time.Time
	reason := ""
	for _, c := range pull.Commits.Nodes[0].Commit.Rollup.Contexts.Nodes {
		switch {
		case now.Sub(c.StartedAt) > jobsKeep:
		case c.notStarted != "":
			if c.StartedAt.After(notStarted) {
				reason, notStarted = c.notStarted, c.StartedAt
			}
		case c.Suite.App.Slug == actionsApp && (c.Conclusion == "SUCCESS" || c.Conclusion == "FAILURE") && c.StartedAt.After(started):
			started = c.StartedAt
		}
	}

	account := all[owner]
	tell := false
	switch {
	case reason != "":
		// Another job of the commit can run on your own machine: that one
		// starts always, so it says nothing.
		if !slices.Contains(account.Repos, slug) {
			account.Repos = append(account.Repos, slug)
			changed = true
		}
		if account.Paths[slug] != primary {
			if account.Paths == nil {
				account.Paths = map[string]string{}
			}
			account.Paths[slug] = primary
			changed = true
		}
		var newer bool
		newer, tell = account.didNotStart(notStarted, reason)
		changed = changed || newer
	case slices.Contains(account.Repos, slug):
		changed = account.didStart(started) || changed
	}
	if !changed {
		return nil
	}
	if len(account.Repos) > 0 {
		all[owner] = account
	}
	if err := saveJobAccounts(all); err != nil {
		return err
	}

	if tell {
		a.tellStopped(owner, reason, worktree)
	}
	return nil
}

func (a *app) tellStopped(owner, reason, worktree string) {
	a.tell("GitHub does not start the checks of "+owner, "It says: "+reason, "Ping", worktree)
}

// jobsStopped says since when GitHub starts no jobs in the repo, and why; ""
// when it does, as far as the watch saw.
func jobsStopped(slug string) (why string, at time.Time) {
	owner, _, _ := strings.Cut(slug, "/")
	all, err := loadJobAccounts()
	if err != nil {
		return "", time.Time{}
	}
	account := all[owner]
	if !slices.Contains(account.Repos, slug) || !account.stopped() || time.Since(account.NotStarted) > jobsKeep {
		return "", time.Time{}
	}
	return account.Told, account.NotStarted
}
