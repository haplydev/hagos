package phone

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/voice"
)

// A call with Hagos (internal/voice). phone/call.html is the page for it:
//
//	GET  /api/call              can you call now, and which way the sound goes
//	POST /api/call              {"type", "sdp"}: starts one, and gives the other side
//	GET  /api/call/{id}         what is said and done; ask each second, or it ends
//	POST /api/call/{id}/hangup  ends it
//
// Only the phone gets these (hubRoutes). In a call Hagos uses the same API
// as the app, so it can do nothing the app cannot, and agents on other
// machines work too. It has no command to merge, destroy or press a key:
// those need your tap in the app.

func (rm *Server) callRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/call", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, rm.line.Ready())
	})
	m.HandleFunc("POST /api/call", rm.handleCall)
	m.HandleFunc("GET /api/call/{id}", func(w http.ResponseWriter, r *http.Request) {
		st, err := rm.line.Look(r.PathValue("id"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
		writeJSON(w, st)
	})
	m.HandleFunc("POST /api/call/{id}/hangup", func(w http.ResponseWriter, r *http.Request) {
		rm.line.Hangup(r.PathValue("id"))
		writeJSON(w, map[string]string{"ok": "hung up"})
	})
}

func voiceConfig() (config.VoiceConfig, error) {
	cfg, err := config.Load(nil)
	if err != nil {
		// A parse error can quote private parts of the file.
		return config.VoiceConfig{}, errors.New("the config does not load. Run hagos config on the hub to see why")
	}
	return cfg.Voice, nil
}

func (rm *Server) handleCall(w http.ResponseWriter, r *http.Request) {
	var offer voice.Media
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10)).Decode(&offer) != nil || offer.Type == "" {
		http.Error(w, `send {"type": "webrtc", "sdp": "..."}`, http.StatusBadRequest)
		return
	}
	if ready := rm.line.Ready(); !ready.On {
		http.Error(w, ready.Why, http.StatusConflict)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	id, answer, err := rm.line.Start(ctx, offer)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	fmt.Println("phone call: started")
	writeJSON(w, map[string]any{"id": id, "answer": answer})
}

// How often news is looked for during a call. Tests make these shorter.
var (
	newsEvery = 5 * time.Second
	newsStart = time.Minute // how long an agent may take to begin or to show, or be gone
)

// replyEnd is how much of an agent's reply Hagos reads in a call: the end,
// where an agent asks what it wants to know.
const replyEnd = 3000

// callCommands are what Hagos can do in one call.
func (rm *Server) callCommands() []voice.Command {
	c := &callWork{rm: rm, api: rm.Mux(), followed: map[string]bool{}}
	agent := voice.Param{Name: "agent", Description: "The agent's id from list_agents"}
	return []voice.Command{
		{
			Name:        "list_agents",
			Description: "The agents there are now: their id, name, repo, status and pull request. Use it to find an agent.",
			Run:         c.listAgents,
		},
		{
			// On its own, as others can write these texts: the title of an
			// issue, for example.
			Name:        "describe_agents",
			Description: "What each agent works on, in a sentence. Use it when the name does not tell enough.",
			Kind:        voice.Reads,
			Run:         c.describeAgents,
		},
		{
			Name:        "list_repos",
			Description: "The repos new work can start in.",
			Run:         c.listRepos,
		},
		{
			Name:        "read_reply",
			Description: "What an agent said last. For one that waits for the person, also the end of its screen, with its question.",
			Params:      []voice.Param{agent},
			Kind:        voice.Reads,
			Run:         c.readReply,
		},
		{
			Name:        "prompt_agent",
			Description: "Send a message to an agent that is done. Not to one that works or waits for the person.",
			Params:      []voice.Param{agent, {Name: "text", Description: "The message, in full sentences"}},
			Kind:        voice.Changes,
			Run:         c.promptAgent,
		},
		{
			Name:        "start_work",
			Description: "Start a new agent on a task, in a new copy of a repo.",
			Params: []voice.Param{
				{Name: "task", Description: "What to do, in full sentences, or the ID of an issue"},
				{Name: "repo", Description: "A repo from list_repos. Leave it out when the person named none", Optional: true},
			},
			Kind: voice.Changes,
			Run:  c.startWork,
		},
		{
			Name:        "save_draft",
			Description: "Save an idea for later, without starting anything.",
			Params: []voice.Param{
				{Name: "text", Description: "The idea, in full sentences"},
				{Name: "repo", Description: "A repo from list_repos, if the person named one", Optional: true},
			},
			Kind: voice.Changes,
			Run:  c.saveDraft,
		},
	}
}

// callWork is what the commands of one call share.
type callWork struct {
	rm  *Server
	api http.Handler // the app's own API

	mu       sync.Mutex
	followed map[string]bool // the agents whose news this call tells, by pane

	newsLook looks[[]Agent] // see news
}

func (c *callWork) listAgents(ctx context.Context, _ *voice.Call, _ map[string]string) (string, error) {
	agents, silent, err := c.agents(ctx)
	if err != nil {
		return "", err
	}
	if len(agents) == 0 {
		return "No agents run now.\n" + c.noAnswer(silent), nil
	}

	var b strings.Builder
	for _, a := range agents {
		fmt.Fprintf(&b, "id %s | %s | repo %s | %s", a.Pane, a.Name, config.FirstNonEmpty(a.Repo, "none"), callStatus(a.Status))
		if a.PRNumber > 0 {
			fmt.Fprintf(&b, " | pull request %d: %s", a.PRNumber, a.PRStatus)
		}
		b.WriteString("\n")
	}
	return b.String() + c.noAnswer(silent), nil
}

func (c *callWork) describeAgents(ctx context.Context, _ *voice.Call, _ map[string]string) (string, error) {
	agents, silent, err := c.agents(ctx)
	if err != nil {
		return "", err
	}

	var b strings.Builder
	for _, a := range agents {
		fmt.Fprintf(&b, "id %s | %s | %s: %s\n", a.Pane, a.Name, callStatus(a.Status), config.FirstNonEmpty(oneLine(a.Description, 160), "nothing known"))
	}
	return config.FirstNonEmpty(b.String(), "No agents run now.\n") + c.noAnswer(silent), nil
}

const unknown = "status not known"

func callStatus(status string) string {
	switch status {
	case "working":
		return "working"
	case "blocked":
		return "waits for the person"
	case "idle", "done":
		return "done"
	}
	return unknown
}

func oneLine(s string, n int) string {
	return config.Truncate(strings.Join(strings.Fields(s), " "), n)
}

func (c *callWork) listRepos(context.Context, *voice.Call, map[string]string) (string, error) {
	repos := c.rm.repoNames()
	if len(repos) == 0 {
		return "There are no repos.", nil
	}
	return strings.Join(repos, "\n"), nil
}

// agents are the agents of all machines, looked at now. silent are the
// machines that did not answer. The app's list can be older, as it asks the
// other machines in the background: fine to look at, but a message must not
// go to an agent that got a question since.
func (c *callWork) agents(ctx context.Context) (agents []Agent, silent []string, err error) {
	var machines []fleet.Machine
	if c.rm.deps.Remotes != nil {
		machines = c.rm.deps.Remotes()
	}
	found := make([][]Agent, len(machines))
	failed := make([]bool, len(machines))
	asked := make(chan struct{})
	go func() {
		defer close(asked)
		InParallel(len(machines), 8, func(i int) {
			var old bool
			var err error
			found[i], old, err = remoteAgentsOf(machines[i])
			failed[i] = err != nil
			for j := range found[i] {
				if old {
					found[i][j].Status = "unknown" // it can have got a question since
				}
			}
		})
	}()

	mine, _, err := c.rm.agentList.start(0, func() agentsReply {
		agents, err := c.rm.agents()
		return agentsReply{agents, err}
	})(ctx)
	<-asked // each has its own timeout
	if err == nil {
		err = mine.err
	}
	if err != nil {
		return nil, nil, fmt.Errorf("could not look at the agents: %w", err)
	}

	agents = slices.Clone(mine.agents)
	for i, m := range machines {
		agents = append(agents, found[i]...)
		if failed[i] {
			silent = append(silent, m.Name)
		}
	}
	return agents, silent, nil
}

// news are the agents for follow and followStart. All that follow in one
// call share a look, so more agents do not ask the machines more.
func (c *callWork) news() []Agent {
	agents, _, _ := c.newsLook.start(newsEvery/2, func() []Agent {
		agents, _, _ := c.agents(context.Background())
		return agents
	})(context.Background())
	return agents
}

// noAnswer says whose agents are not in a list: those of silent, and of the
// machines the watch does not reach now. Their names are in the config:
// asking them how they are (Deps.Machines) takes long when one is offline.
func (c *callWork) noAnswer(silent []string) string {
	if cfg, err := config.Load(nil); err == nil && c.rm.deps.Remotes != nil {
		for _, m := range fleet.Machines(cfg) {
			if _, online := c.rm.remoteMachine(m.Name); !m.Local && !online {
				silent = append(silent, m.Name)
			}
		}
	}
	if len(silent) == 0 {
		return ""
	}
	return "These machines do not answer now, so their agents are not in the list: " + strings.Join(silent, ", ") + "\n"
}

// agent finds the agent the model means: by its id, or by its name when
// only one has it.
func (c *callWork) agent(ctx context.Context, id string) (Agent, error) {
	agents, silent, err := c.agents(ctx)
	if err != nil {
		return Agent{}, err
	}

	var named []Agent
	for _, a := range agents {
		if a.Pane == id {
			return c.fresh(a), nil
		}
		if strings.EqualFold(a.Name, id) {
			named = append(named, a)
		}
	}
	switch len(named) {
	case 0:
		return Agent{}, fmt.Errorf("there is no agent %s; look in list_agents. %s", oneLine(id, 60), c.noAnswer(silent))
	case 1:
		return c.fresh(named[0]), nil
	}
	return Agent{}, fmt.Errorf("%d agents are called %s; use the id from list_agents", len(named), named[0].Name)
}

// fresh is a with its status now: on a busy machine the list of this
// machine's agents can be a bit old (looks.go).
func (c *callWork) fresh(a Agent) Agent {
	if a.Machine == "" {
		if ag, ok := c.rm.agentFor(a.Pane); ok {
			a.Status = ag.AgentStatus
		}
	}
	return a
}

func (c *callWork) readReply(ctx context.Context, _ *voice.Call, args map[string]string) (string, error) {
	a, err := c.agent(ctx, args["agent"])
	if err != nil {
		return "", err
	}

	var chat struct {
		Messages    []Message `json:"messages"`
		Unsupported bool      `json:"unsupported"`
	}
	if err := c.call(ctx, http.MethodGet, agentPath(a, "messages"), nil, &chat); err != nil {
		return "", err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s: %s.\n", a.Name, callStatus(a.Status))
	last := slices.IndexFunc(reversed(chat.Messages), func(m Message) bool { return m.From == "agent" })
	switch {
	case chat.Unsupported:
		fmt.Fprintf(&b, "Hagos cannot read what %s writes. The person can look in the app.\n", a.Kind)
	case last < 0:
		b.WriteString("It has written nothing yet.\n")
	default:
		fmt.Fprintf(&b, "It wrote this last:\n<agent>\n%s\n</agent>\n", lastRunes(reversed(chat.Messages)[last].Text, replyEnd))
	}

	if a.Status == "blocked" {
		var screen struct {
			Lines []ScreenLine `json:"lines"`
		}
		if err := c.call(ctx, http.MethodGet, agentPath(a, "screen"), nil, &screen); err != nil {
			return "", err
		}
		fmt.Fprintf(&b, "The end of its screen:\n<agent>\n%s\n</agent>\nThe person answers this in the app.\n", screenEnd(screen.Lines, 20))
	}
	return b.String(), nil
}

func reversed(msgs []Message) []Message {
	out := slices.Clone(msgs)
	slices.Reverse(out)
	return out
}

func lastRunes(s string, n int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= n {
		return string(r)
	}
	return "…" + string(r[len(r)-n:])
}

// screenEnd is the text of the last n lines that have any.
func screenEnd(lines []ScreenLine, n int) string {
	var out []string
	for _, l := range lines {
		var b strings.Builder
		for _, r := range l.Runs {
			b.WriteString(r.Text)
		}
		if text := strings.TrimSpace(b.String()); text != "" {
			out = append(out, text)
		}
	}
	return strings.Join(out[max(0, len(out)-n):], "\n")
}

func (c *callWork) promptAgent(ctx context.Context, call *voice.Call, args map[string]string) (string, error) {
	text := strings.TrimSpace(args["text"])
	// "/hagos destroy" and "!rm" run at once in an agent, with no model that
	// thinks about them.
	if first := []rune(text); len(first) == 0 || !unicode.IsLetter(first[0]) && !unicode.IsDigit(first[0]) {
		return "", errors.New("not sent: a message must start with a word, not with a sign like / or !")
	}
	a, err := c.agent(ctx, args["agent"])
	if err != nil {
		return "", err
	}
	switch a.Status {
	case "idle", "done":
	case "working":
		return "", fmt.Errorf("not sent: %s still works; try again when it is done", a.Name)
	case "blocked":
		return "", fmt.Errorf("not sent: %s waits for an answer, and the person gives it in the app", a.Name)
	default:
		return "", fmt.Errorf("not sent: Hagos does not know what %s is doing now", a.Name)
	}

	if err := c.call(ctx, http.MethodPost, agentPath(a, "prompt"), map[string]string{"text": text}, nil); err != nil {
		return "", err
	}
	go c.follow(call, a.Pane, a.Name)
	return "Sent to " + a.Name + ": " + text, nil
}

func agentPath(a Agent, rest string) string {
	return "/api/agents/" + url.PathEscape(a.Pane) + "/" + rest
}

func (c *callWork) startWork(ctx context.Context, call *voice.Call, args map[string]string) (string, error) {
	task := strings.TrimSpace(args["task"])
	repo, err := c.repo(args["repo"])
	if err != nil {
		return "", err
	}
	if repo == "" && c.rm.deps.RepoChoices != nil {
		choices, err := c.rm.deps.RepoChoices(task)
		if err != nil {
			return "", err
		}
		if repo = choices.Repo; repo == "" {
			return "", errors.New("not started: ask the person which repo. " + choices.Reason)
		}
	}

	var job struct{ ID, Message string }
	if err := c.call(ctx, http.MethodPost, "/api/start", map[string]string{"text": task, "repo": repo}, &job); err != nil {
		return "", err
	}
	go c.followStart(call, job.ID, task)
	return job.Message, nil
}

// repo is the repo the model means, as repoNames has it: owner/name, or the
// name when only one has it. "" stays "".
func (c *callWork) repo(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", nil
	}

	var found []string
	for _, r := range c.rm.repoNames() {
		if strings.EqualFold(r, name) {
			return r, nil
		}
		if _, short, _ := strings.Cut(r, "/"); strings.EqualFold(short, name) {
			found = append(found, r)
		}
	}
	switch len(found) {
	case 0:
		return "", fmt.Errorf("there is no repo %s; look in list_repos", oneLine(name, 60))
	case 1:
		return found[0], nil
	}
	return "", errors.New("more than one repo has that name: " + strings.Join(found, ", "))
}

func (c *callWork) saveDraft(ctx context.Context, _ *voice.Call, args map[string]string) (string, error) {
	repo, err := c.repo(args["repo"])
	if err != nil {
		return "", err
	}
	if err := c.call(ctx, http.MethodPost, "/api/drafts", map[string]string{"text": args["text"], "repo": repo}, nil); err != nil {
		return "", err
	}
	return "Saved as a draft: " + oneLine(args["text"], 200), nil
}

// followStart tells when a start fails or waits in the queue, and else
// follows the new agent.
func (c *callWork) followStart(call *voice.Call, id, task string) {
	task = oneLine(task, 80)
	var job Job
	for job.Status != "done" {
		if !wait(call) {
			return
		}
		if c.call(context.Background(), http.MethodGet, "/api/jobs/"+url.PathEscape(id), nil, &job) != nil {
			call.Tell(fmt.Sprintf("Hagos lost track of the start of %q. The person can look in the app.", task))
			return
		}

		switch job.Status {
		case "failed":
			call.Tell(fmt.Sprintf("The start of %q failed: %s", task, oneLine(JobError(job.Log), 200)))
			return
		case "queued":
			call.Tell(fmt.Sprintf("There is no room for %q now. It waits in the queue and starts by itself, but this call does not tell when.", task))
			return
		}
	}

	// On another machine it can take a moment before the agent shows.
	_, short, _ := strings.Cut(job.Repo, "/")
	for began := time.Now(); time.Since(began) < newsStart; {
		agents := c.news()
		for _, a := range agents {
			// The same name can be in two repos.
			if job.Name != "" && a.Name == job.Name && (job.Repo == "" || a.Repo == job.Repo || a.Repo == short) {
				c.follow(call, a.Pane, a.Name)
				return
			}
		}
		if !wait(call) {
			return
		}
	}
	call.Tell(fmt.Sprintf("The work on %q has started, but Hagos does not find its agent, so this call does not tell when it is done.", task))
}

// follow tells when the agent in pane waits for you, and when it is done.
// One call follows an agent once, so you hear it once. When it stops before
// that, it says so.
func (c *callWork) follow(call *voice.Call, pane, name string) {
	c.mu.Lock()
	already := c.followed[pane]
	c.followed[pane] = true
	c.mu.Unlock()
	if already {
		return
	}
	defer func() {
		c.mu.Lock()
		delete(c.followed, pane)
		c.mu.Unlock()
	}()

	began, seen := time.Now(), time.Now()
	worked, status := false, ""
	for wait(call) {
		agents := c.news()
		i := slices.IndexFunc(agents, func(a Agent) bool { return a.Pane == pane && callStatus(a.Status) != unknown })
		if i < 0 {
			// Destroyed, a look that failed, or a busy machine: give it time.
			if time.Since(seen) > newsStart {
				call.Tell("Hagos does not see what " + name + " does any more. It is destroyed, or its machine is busy or does not answer.")
				return
			}
			continue
		}
		seen = time.Now()
		before := status
		status = agents[i].Status

		switch {
		case status == "working":
			worked = true
		case status == "blocked" && before != "blocked":
			worked = true
			call.Tell(name + " waits for an answer. The person gives it in the Hagos app.")
		case (status == "idle" || status == "done") && worked:
			call.Tell(name + " is done. Offer to read what it wrote.")
			return
		case !worked && time.Since(began) > newsStart:
			call.Tell(name + " is done already, or did not begin. Offer to read what it wrote.")
			return
		}
	}
}

// wait waits for the next look. It is false when the call is over.
func wait(call *voice.Call) bool {
	select {
	case <-call.Done():
		return false
	case <-time.After(newsEvery):
		return true
	}
}

// call asks the app's own API, as the app does, without the network. An
// error is the text the app would show.
func (c *callWork) call(ctx context.Context, method, path string, body, into any) error {
	data := []byte{}
	if body != nil {
		var err error
		if data, err = json.Marshal(body); err != nil {
			return err
		}
	}
	r, err := http.NewRequestWithContext(ctx, method, path, bytes.NewReader(data))
	if err != nil {
		return err
	}
	r.Header.Set("Content-Type", "application/json")

	w := &localAnswer{header: http.Header{}, code: http.StatusOK}
	c.api.ServeHTTP(w, r)
	if w.code/100 != 2 {
		return errors.New(oneLine(w.body.String(), 400))
	}
	if into == nil {
		return nil
	}
	return json.Unmarshal(w.body.Bytes(), into)
}

// localAnswer keeps an answer of a handler.
type localAnswer struct {
	header http.Header
	code   int
	body   bytes.Buffer
}

func (w *localAnswer) Header() http.Header         { return w.header }
func (w *localAnswer) WriteHeader(code int)        { w.code = code }
func (w *localAnswer) Write(p []byte) (int, error) { return w.body.Write(p) }
