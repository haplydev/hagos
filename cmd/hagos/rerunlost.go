package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/git"
)

// Checks that were lost while GitHub started no jobs (notstarted.go) run
// again when it starts jobs again: on the last commit of the default branch in
// each repo, then on your open PRs and those of bots. One run at a time, and
// the next one when a job of the one before has started. So a spending limit
// that is reached again stops it.
//
// Nothing says when the payment is fixed. A push shows it. Without one, Hagos
// runs one lost run again now and then. GitHub bills nothing for a job that
// does not start.

const (
	rerunTick = time.Minute

	// rerunEvery is the time between tries while the account is stopped, and
	// rerunSlow the time after rerunOften tries of the same run. GitHub runs a
	// run again at most 50 times. After rerunMost tries it is left alone, so
	// that it can still run when jobs start.
	rerunEvery = time.Hour
	rerunSlow  = 6 * time.Hour
	rerunOften = 24
	rerunMost  = 40

	// rerunWait is how long a run that was started again may take to start a
	// job, or to say that it does not.
	rerunWait = time.Hour

	// rerunAfterError is the wait after GitHub did not answer.
	rerunAfterError = 15 * time.Minute
)

// releaseWords are in the name of a workflow or job that sends something out.
// A person starts those.
var releaseWords = regexp.MustCompile(`(?i)release|publish|deploy`)

// namedEvents start runs that are only named when they were lost on the default
// branch's last commit, and never run again. A push here is one of a tag.
var namedEvents = []string{"push", "release", "schedule", "workflow_dispatch"}

// lostRun is a run of a workflow with jobs GitHub did not start.
type lostRun struct {
	Repo     string    `json:"repo"`         // owner/name
	PR       int       `json:"pr,omitempty"` // 0 for the default branch
	Workflow string    `json:"workflow"`
	Run      int64     `json:"run"`
	Attempt  int       `json:"attempt"` // the attempt that was lost
	Jobs     []string  `json:"jobs"`    // the names of the jobs that did not start
	At       time.Time `json:"at"`      // when it was started again
}

func (r lostRun) String() string {
	if r.PR > 0 {
		return fmt.Sprintf("%s on %s#%d", r.Workflow, r.Repo, r.PR)
	}
	return r.Workflow + " in " + r.Repo
}

// rerunLost takes the next step for each account with lost runs. The watch
// calls it once a minute.
func (a *app) rerunLost() {
	if _, err := os.Stat(jobsFile()); err != nil {
		return
	}
	if _, err := exec.LookPath("gh"); err != nil {
		return
	}

	feedbackRunning.Lock()
	defer feedbackRunning.Unlock()
	if a.prs.paused() {
		return
	}

	say := func(owner string, err error) {
		fmt.Printf("%s  %s: run lost checks again: %v\n", time.Now().Format("15:04:05"), owner, err)
	}
	all, err := loadJobAccounts()
	if err != nil {
		say("GitHub", err)
		return
	}
	now := time.Now()
	if dropOldAccounts(all, now) {
		if err := saveJobAccounts(all); err != nil {
			say("GitHub", err)
			return
		}
	}

	for _, owner := range config.SortedKeys(all) {
		j := all[owner]
		if !j.due(now) {
			continue
		}

		news, err := j.step(rerunRepos(a.cfg, j), now)
		if err != nil {
			a.prs.noteRateLimit(err)
			say(owner, err)
		}

		// Told only when it is saved, or you would hear it every minute.
		all[owner] = j
		if err := saveJobAccounts(all); err != nil {
			say(owner, err)
			return
		}
		switch {
		case news.stopped != "":
			a.tellStopped(owner, news.stopped, "")
		case news.over != "":
			a.tell("GitHub starts jobs for "+owner+" again", news.over, "Glass", "")
		}
	}
}

// rerunRepos are the account's repos where Hagos runs lost checks again: those
// where it acts on checks by itself.
func rerunRepos(cfg config.Config, j jobAccount) map[string]bool {
	paths := map[string]string{}
	missing := false
	for _, repo := range j.Repos {
		if _, err := os.Stat(j.Paths[repo]); err == nil {
			paths[repo] = j.Paths[repo]
		} else {
			missing = true
		}
	}
	if missing { // moved, or from an older Hagos
		known := config.KnownRepos(cfg)
		slugs := eachRepo(known, func(kr config.KnownRepo) string { return git.RepoSlug(kr.Path) })
		for _, repo := range j.Repos {
			i := slices.IndexFunc(slugs, func(slug string) bool { return strings.EqualFold(slug, repo) })
			if paths[repo] == "" && i >= 0 {
				paths[repo] = known[i].Path
			}
		}
	}

	on := map[string]bool{}
	for repo, path := range paths {
		rc, err := config.Load(&git.Repo{Name: filepath.Base(path), Primary: path, Checkout: path})
		on[repo] = err == nil && (rc.FixChecksOn() || rc.AutoMergeOn())
	}
	return on
}

// due tells whether there is something to do for the account now.
func (j jobAccount) due(now time.Time) bool {
	switch {
	case now.Before(j.Next):
		return false
	case j.Try != nil:
		return true
	case j.stopped():
		return now.Sub(j.NotStarted) >= rerunEvery // a push was as good as a try
	}
	return j.Lost
}

// rerunNews is what you should hear after a step.
type rerunNews struct {
	stopped string // GitHub's reason, when it is new
	over    string // what was run again, when all is done
}

// step looks at the run that was started again, or starts the next one.
func (j *jobAccount) step(on map[string]bool, now time.Time) (rerunNews, error) {
	if j.Try != nil {
		reason, err := j.lookAtTry(now)
		if err != nil {
			j.Next = now.Add(rerunAfterError)
		}
		return rerunNews{stopped: reason}, err
	}

	next, left, err := j.nextLost(on)
	switch {
	case next != nil:
		return rerunNews{}, errors.Join(err, j.rerun(next, now))
	case err != nil:
		j.Next = now.Add(rerunAfterError)
		return rerunNews{}, err
	case j.stopped():
		j.Next = now.Add(rerunEvery) // nothing to try with; a push tells
		return rerunNews{}, nil
	}

	for _, id := range slices.Sorted(maps.Keys(j.Skip)) {
		left = append(left, j.Skip[id])
	}
	over := rerunSummary(j.Reran, left)
	j.Lost, j.Reran, j.Skip, j.Next = false, nil, nil, time.Time{}
	return rerunNews{over: over}, nil
}

// rerun starts all jobs of r again. Only the failed ones, or one of them, is
// not enough: GitHub then copies the others without the text that they did
// not start, and they look like failures of the code.
func (j *jobAccount) rerun(r *lostRun, now time.Time) error {
	_, err := ghOutput("", "api", "-X", "POST", fmt.Sprintf("repos/%s/actions/runs/%d/rerun", r.Repo, r.Run))
	if err == nil {
		r.At = now
		j.Try, j.Next = r, time.Time{}
		return nil
	}

	msg := git.GHError(err)
	// GitHub says no: the run is older than 30 days, or you may not.
	refused := strings.Contains(msg, "HTTP 4") && !strings.Contains(msg, "HTTP 429") && !strings.Contains(strings.ToLower(msg), "rate limit")
	if refused {
		j.skip(*r)
	} else {
		j.Next = now.Add(rerunAfterError)
	}
	return fmt.Errorf("%s: %s", r, msg)
}

// skip leaves r alone until the lost runs are done.
func (j *jobAccount) skip(r lostRun) {
	if j.Skip == nil {
		j.Skip = map[int64]string{}
	}
	j.Skip[r.Run] = r.String()
}

// lookAtTry sees whether GitHub started the jobs this time. It gives GitHub's
// reason when it did not and you have not heard that one.
func (j *jobAccount) lookAtTry(now time.Time) (reason string, err error) {
	try := *j.Try
	jobs, err := jobsOf(try.Repo, try.Run)
	if err != nil {
		if now.Sub(try.At) > rerunWait {
			j.Try = nil
			j.skip(try)
		}
		return "", err
	}

	var started time.Time
	cancelled, open := 0, false
	for _, job := range jobs {
		if job.Attempt <= try.Attempt {
			continue // just after the start GitHub can still give the old jobs
		}

		// Any job: in a matrix another one can be lost than the last time, and
		// the one from then is cancelled.
		if job.notStarted != "" {
			j.Try = nil
			wait := rerunEvery
			if job.Attempt >= rerunOften {
				wait = rerunSlow
			}
			j.Next = now.Add(wait)
			if _, tell := j.didNotStart(job.StartedAt, job.notStarted); tell {
				reason = job.notStarted
			}
			return reason, nil
		}

		// GitHub's text can come after the failure.
		open = open || job.Status != "completed" || (job.Conclusion == "failure" && len(job.Steps) == 0)

		// A job on your own machine starts always, so only the lost ones count.
		if !slices.Contains(try.Jobs, job.Name) {
			continue
		}
		if job.Status == "in_progress" || len(job.Steps) > 0 {
			started = job.StartedAt
		} else if job.Conclusion == "cancelled" || job.Conclusion == "skipped" {
			cancelled++
		}
	}

	switch {
	case !started.IsZero():
		j.Try = nil
		j.didStart(started)
		j.Reran = append(j.Reran, try)
	case cancelled == len(try.Jobs) && !open:
		// A newer push took its place, or a person stopped it. It says nothing
		// of the account, and the next run need not wait.
		j.Try = nil
	case now.Sub(try.At) > rerunWait: // GitHub has a long queue
		j.Try = nil
		j.skip(try)
		return "", fmt.Errorf("%s: no job started in an hour, so it is left alone", try)
	}
	return "", nil
}

// --- finding the lost runs ---

// runHead is a commit whose checks still matter.
type runHead struct {
	repo, sha string
	pr        int    // 0 for the default branch
	branch    string // the default branch, or the PR's
}

type workflowRun struct {
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	Path       string `json:"path"`
	Event      string `json:"event"`
	Branch     string `json:"head_branch"`
	Conclusion string `json:"conclusion"`
	Attempt    int    `json:"run_attempt"`
	Workflow   int64  `json:"workflow_id"`
}

type workflowJob struct {
	ID         string            `json:"node_id"` // also the ID of its check
	Name       string            `json:"name"`
	Status     string            `json:"status"`
	Conclusion string            `json:"conclusion"`
	Attempt    int               `json:"run_attempt"`
	StartedAt  time.Time         `json:"started_at"`
	Steps      []json.RawMessage `json:"steps"`

	notStarted string // why GitHub did not start it
}

// nextLost finds the first lost run that Hagos may run again. When there is
// none, left says what was lost and is not run again. An error can come with a
// run: another repo gave no answer.
func (j *jobAccount) nextLost(on map[string]bool) (next *lostRun, left []string, err error) {
	var main, prs []runHead
	for _, repo := range j.Repos {
		if !on[repo] {
			left = append(left, repo+" (auto_fix_checks and auto_merge are off, or it is not on this machine)")
			continue
		}

		heads, e := headsOf(repo)
		if e == nil && len(heads) == 0 {
			left = append(left, repo+" (gh cannot see it)")
		}
		err = errors.Join(err, e)
		for _, h := range heads {
			if h.pr == 0 {
				main = append(main, h)
			} else {
				prs = append(prs, h)
			}
		}
	}

	for _, h := range slices.Concat(main, prs) {
		r, l, e := j.lostIn(h)
		if r != nil {
			return r, nil, err
		}
		left, err = append(left, l...), errors.Join(err, e)
	}
	return nil, left, err
}

// lostIn is nextLost for one commit. On the default branch it also names what
// was lost there and is no check: see namedEvents.
func (j *jobAccount) lostIn(h runHead) (next *lostRun, left []string, err error) {
	var res struct {
		Runs []workflowRun `json:"workflow_runs"`
	}
	if err := ghJSON(&res, fmt.Sprintf("repos/%s/actions/runs?head_sha=%s&per_page=100", h.repo, h.sha)); err != nil {
		return nil, nil, err
	}

	type key struct {
		workflow      int64
		event, branch string
	}
	seen := map[key]bool{}
	for _, run := range res.Runs {
		// The newest is first, and stands for the older ones.
		k := key{run.Workflow, run.Event, run.Branch}
		check := (run.Event == "push" || run.Event == "pull_request") && run.Branch == h.branch
		if seen[k] || (!check && (h.pr > 0 || !slices.Contains(namedEvents, run.Event))) {
			continue
		}
		seen[k] = true
		if _, skipped := j.Skip[run.ID]; skipped || run.Conclusion != "failure" {
			continue
		}

		jobs, err := jobsOf(h.repo, run.ID)
		if err != nil {
			return nil, left, err
		}
		r := lostRun{Repo: h.repo, PR: h.pr, Workflow: config.Truncate(oneLine(termSafe(run.Name)), 60), Run: run.ID, Attempt: run.Attempt}
		sends, mixed := !check || releaseWords.MatchString(run.Name+" "+run.Path), false
		for _, job := range jobs {
			sends = sends || releaseWords.MatchString(job.Name)
			if job.notStarted != "" {
				r.Jobs = append(r.Jobs, job.Name)
			}
			mixed = mixed || len(job.Steps) > 0
		}
		if len(r.Jobs) == 0 {
			continue // a real failure
		}

		// The commit can also be the last one of a branch that was merged. Its
		// checks are not news: those of the default branch stand for them.
		if run.Branch != h.branch {
			merged, err := hadPR(h.repo, run.Branch)
			if err != nil {
				return nil, left, err
			}
			if merged {
				continue
			}
			r.Workflow += " on " + config.Truncate(oneLine(termSafe(run.Branch)), 60)
		}

		// A workflow that only runs on the default branch is no check of the
		// code: it can send something out, whatever its name is.
		if !sends && h.pr == 0 {
			checks, err := runsElsewhere(h, run.Workflow)
			if err != nil {
				return nil, left, err
			}
			sends = !checks
		}
		if sends {
			left = append(left, r.String())
			continue
		}

		// Some of its jobs start, as on your own machine. That machine should
		// not run them every hour only to see if the others start.
		if j.stopped() && (mixed || run.Attempt >= rerunMost) {
			continue
		}
		return &r, nil, nil
	}
	return nil, left, nil
}

const headsQuery = `query($owner: String!, $name: String!) {
  repository(owner: $owner, name: $name) {
    defaultBranchRef { name target { oid } }
    pullRequests(states: OPEN, first: 100, orderBy: {field: CREATED_AT, direction: DESC}) {
      nodes { number headRefName headRefOid author { login __typename } }
    }
  }
}`

// headsOf gives the last commit of the repo's default branch, and of your open
// PRs and those of bots. A repo that is gone, or that gh may not see, has none.
func headsOf(repo string) ([]runHead, error) {
	owner, name, _ := strings.Cut(repo, "/")
	var res struct {
		Data struct {
			Repository struct {
				Default struct {
					Name   string `json:"name"`
					Target struct {
						OID string `json:"oid"`
					} `json:"target"`
				} `json:"defaultBranchRef"`
				PRs struct {
					Nodes []struct {
						Number int    `json:"number"`
						Branch string `json:"headRefName"`
						Head   string `json:"headRefOid"`
						Author struct {
							Login string `json:"login"`
							Type  string `json:"__typename"`
						} `json:"author"`
					} `json:"nodes"`
				} `json:"pullRequests"`
			} `json:"repository"`
		} `json:"data"`
	}
	err := ghJSON(&res, "graphql", "-f", "owner="+owner, "-f", "name="+name, "-f", "query="+headsQuery)
	if err != nil {
		if strings.Contains(err.Error(), "Could not resolve to a Repository") {
			return nil, nil
		}
		return nil, fmt.Errorf("%s: %w", repo, err)
	}

	var heads []runHead
	r := res.Data.Repository
	if r.Default.Target.OID != "" {
		heads = append(heads, runHead{repo: repo, sha: r.Default.Target.OID, branch: r.Default.Name})
	}
	for _, pr := range r.PRs.Nodes {
		other, err := someoneElses("", prAuthor{Login: pr.Author.Login, IsBot: pr.Author.Type == "Bot"})
		if err != nil {
			return heads, err
		}
		if !other {
			heads = append(heads, runHead{repo: repo, sha: pr.Head, pr: pr.Number, branch: pr.Branch})
		}
	}
	return heads, nil
}

// jobsOf gives the jobs of the run's last attempt, and why GitHub did not
// start the ones it did not.
func jobsOf(repo string, run int64) ([]workflowJob, error) {
	var res struct {
		Jobs []workflowJob `json:"jobs"`
	}
	if err := ghJSON(&res, fmt.Sprintf("repos/%s/actions/runs/%d/jobs?per_page=100", repo, run)); err != nil {
		return nil, err
	}

	var ask []string
	for _, job := range res.Jobs {
		if job.Conclusion == "failure" && len(job.Steps) == 0 {
			ask = append(ask, job.ID)
		}
	}
	if len(ask) == 0 {
		return res.Jobs, nil
	}

	looks := map[string]jobLook{}
	if err := lookAtJobs("", ask, looks); err != nil {
		return nil, err
	}
	for i, job := range res.Jobs {
		res.Jobs[i].notStarted = looks[job.ID].why
	}
	return res.Jobs, nil
}

// runsElsewhere tells whether the workflow has also run for a PR: by its own
// event, or by a push to its branch. A push run on another name than the default
// branch is not enough, as that can be a tag.
func runsElsewhere(h runHead, workflow int64) (bool, error) {
	var res struct {
		Runs []workflowRun `json:"workflow_runs"`
	}
	runs := fmt.Sprintf("repos/%s/actions/workflows/%d/runs", h.repo, workflow)
	if err := ghJSON(&res, runs+"?event=pull_request&per_page=1"); err != nil {
		return false, err
	}
	if len(res.Runs) > 0 {
		return true, nil
	}

	if err := ghJSON(&res, runs+"?event=push&per_page=100"); err != nil {
		return false, err
	}
	var names []string
	for _, r := range res.Runs {
		if r.Branch != h.branch && !slices.Contains(names, r.Branch) {
			names = append(names, r.Branch)
		}
	}
	for _, name := range names[:min(len(names), 5)] { // one call each
		if found, err := hadPR(h.repo, name); found || err != nil {
			return found, err
		}
	}
	return false, nil
}

// hadPR tells whether branch is or was the branch of a PR. A tag is not.
func hadPR(repo, branch string) (bool, error) {
	owner, _, _ := strings.Cut(repo, "/")
	var prs []struct {
		Number int `json:"number"`
	}
	err := ghJSON(&prs, fmt.Sprintf("repos/%s/pulls?state=all&per_page=1&head=%s", repo, url.QueryEscape(owner+":"+branch)))
	return len(prs) > 0, err
}

// ghJSON reads the answer of gh api into v.
func ghJSON(v any, args ...string) error {
	out, err := ghOutput("", append([]string{"api"}, args...)...)
	if err != nil {
		return errors.New(git.GHError(err))
	}
	return json.Unmarshal(out, v)
}

// rerunSummary says what was run again, and what was not.
func rerunSummary(reran []lostRun, left []string) string {
	repos, prs := map[string]bool{}, map[string]bool{}
	for _, r := range reran {
		if r.PR > 0 {
			prs[fmt.Sprintf("%s#%d", r.Repo, r.PR)] = true
		} else {
			repos[r.Repo] = true
		}
	}

	var where []string
	if n := len(repos); n > 0 {
		where = append(where, fmt.Sprintf("on the default branch in %d repo%s", n, plural(n)))
	}
	if n := len(prs); n > 0 {
		where = append(where, fmt.Sprintf("on %d open PR%s", n, plural(n)))
	}
	text := "Ran nothing again."
	if len(where) > 0 {
		text = "Ran the lost checks again " + strings.Join(where, " and ") + "."
	}
	if len(left) > 0 {
		text += " Not run again: " + strings.Join(left, ", ") + "."
	}
	return text
}
