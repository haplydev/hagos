package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/haplydev/hagos"
	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/mux"
	"github.com/haplydev/hagos/internal/phone"
	"github.com/haplydev/hagos/internal/transcripts"
	"github.com/haplydev/hagos/internal/usage"
)

func toPhoneGCItems(items []gcItem) []phone.GCItem {
	out := make([]phone.GCItem, 0, len(items))
	for _, it := range items {
		out = append(out, phone.GCItem{
			Name: filepath.Base(it.t.path),
			Repo: git.OwnerName(it.t.repo.Primary),
			Path: it.t.path,
			Why:  it.reason,
		})
	}
	return out
}

// newPhoneServer makes the phone app of the watch service. remotes are the
// other machines the watch reaches; it shows their agents too. hooks serves
// /hooks/... next to it.
func newPhoneServer(a *app, remotes func() []fleet.Machine, hooks http.Handler) *phone.Server {
	// Its own app value: handlers run next to the watch loop, with r == nil
	// so gcPlan covers all repos.
	pa := &app{o: a.o, cfg: a.cfg, h: a.h, looker: &mux.Snapshotter{}}
	static, _ := fs.Sub(hagos.PhoneFiles, "phone")

	var gcMu sync.Mutex
	gcTargets := map[string]*target{}

	limits := &usage.LimitsReader{} // remembers the logs it has read
	pieces := &pieceLog{}           // and the events

	return phone.New(phone.Deps{
		StaticFS:        static,
		Cfg:             pa.cfg,
		Session:         pa.o.session,
		Mux:             pa.h,
		Subcommands:     subcommands,
		IsNonPromptTask: isNonPromptWord,
		RepoChoices:     phoneRepoChoices,
		ReviewTabIDs:    pa.reviewTabIDs,
		ReviewState: func(r *git.Repo, cfg config.Config, reviewing bool) string {
			return reviewState(&target{repo: r, cfg: cfg, path: r.Checkout, branch: r.Branch}, reviewing)
		},
		CfgFor:       pa.cfgFor,
		DescribeWork: describeWork,
		ReadTaskJSON: readTaskJSON,
		FindPR: func(path, branch string) *phone.PRSummary {
			pr := a.watchPR(path, branch)
			if pr == nil {
				return nil
			}
			return &phone.PRSummary{Number: pr.Number, URL: pr.URL, Status: pr.status(), Head: pr.HeadOid}
		},
		WaitingPR: waitingPR,
		MergeLook: func(ag mux.Agent, r *git.Repo) (*phone.MergeState, error) {
			return pa.mergeLook(pa.agentTarget(ag, r), a.buttonPR(r.Checkout, r.Branch))
		},
		Merge: func(ag mux.Agent, r *git.Repo, head string) (phone.MergeResult, error) {
			return pa.mergeByHand(pa.agentTarget(ag, r), a.buttonPR(r.Checkout, r.Branch), head)
		},
		AppLook: func(ag mux.Agent, r *git.Repo) phone.AppLook {
			return appLook(pa.agentTarget(ag, r))
		},
		Diff: func(ag mux.Agent, r *git.Repo) (*phone.Diff, error) {
			return agentDiff(pa.agentTarget(ag, r))
		},
		Comment: func(ag mux.Agent, r *git.Repo, comments []phone.DiffComment) (string, error) {
			return pa.phoneComment(pa.agentTarget(ag, r), &ag, comments)
		},
		LostWork: func(r *git.Repo, cfg config.Config) []string {
			return lostWork(&target{repo: r, cfg: cfg, path: r.Checkout, branch: r.Branch}, false)
		},
		StartDestroy: startDestroy,
		ShowPhotos:   showPhotos,
		SawReply:     markSeen,
		Messages: func(ag mux.Agent) ([]phone.Message, int, bool) {
			// The repo's own config, which may have its own review prompt.
			return chatMessages(ag.Kind, ag.Cwd, func() string {
				cfg := pa.cfg
				if r, err := git.Find(ag.Cwd); err == nil {
					cfg = pa.cfgFor(r)
				}
				return reviewMark(cfg)
			})
		},
		EmitFailed: func(repo, text, errMsg string) {
			emitEvent(pluginEvent{
				Type:    "failed",
				Machine: fleet.LocalName(),
				Repo:    repo,
				Start:   text,
				Task:    startTask(text, pa.cfg),
				Error:   errMsg,
			})
		},
		TryLockGC: gcRunning.TryLock,
		UnlockGC:  gcRunning.Unlock,
		GCPlan: func() (remove, keep []phone.GCItem) {
			// A parent can have children on a machine added since the start.
			fresh := &app{o: pa.o, cfg: pa.freshConfig(), h: pa.h, looker: pa.looker}
			rem, kp := fresh.gcPlan(gcScope{})
			gcMu.Lock()
			gcTargets = make(map[string]*target, len(rem))
			for _, it := range rem {
				gcTargets[it.t.path] = it.t
			}
			gcMu.Unlock()
			return toPhoneGCItems(rem), toPhoneGCItems(kp)
		},
		GCRemove: func(path string) error {
			gcMu.Lock()
			t := gcTargets[path]
			gcMu.Unlock()
			if t == nil {
				return fmt.Errorf("worktree %s is no longer in gc plan", path)
			}
			return pa.removeWorktree(t, false, "gc from the phone")
		},
		Plugins:      phonePlugins,
		Pages:        listPluginPages,
		HandlePage:   handlePluginPage,
		HandleAction: handlePluginAction,
		LoopTemplate: loopTemplateDeps(),
		LoopRepeat:   func(id string) (phone.LoopRepeat, error) { return loopRepeat(a.cfg, id) },
		Remotes:      remotes,
		Machines:     pa.machineRows,
		Queue:        phoneQueue,
		ChangeQueue:  changePhoneQueue,
		StreamOf:     streamOf,
		Workstreams: func() ([]phone.Workstream, error) {
			// Pieces can be on a machine added since the start.
			return (&app{o: pa.o, cfg: pa.freshConfig(), h: pa.h, looker: pa.looker}).phoneWorkstreams(pieces)
		},
		WorkstreamPlan: phoneWorkstreamPlan,
		WorkstreamGo: func(name string, plan time.Time) (string, error) {
			// The plan can name a repo added since the start.
			return (&app{o: pa.o, cfg: pa.freshConfig(), h: pa.h}).phoneWorkstreamGo(name, plan)
		},
		WorkstreamRepos: func(goal string) ([]phone.WorkRepo, error) {
			return (&app{o: pa.o, cfg: pa.freshConfig(), h: pa.h}).phoneStreamRepos(goal)
		},
		WorkstreamStart: func(goal string, repos, left []string) ([]string, func(string), error) {
			return (&app{o: pa.o, cfg: pa.freshConfig(), h: pa.h}).phoneStreamStart(goal, repos, left)
		},
		WorkstreamList: func(name string) ([]phone.WorkRepo, error) {
			return (&app{o: pa.o, cfg: pa.freshConfig(), h: pa.h}).phoneListRepos(name)
		},
		WorkstreamChange: func(name string, add, remove []string) (string, error) {
			return (&app{o: pa.o, cfg: pa.freshConfig(), h: pa.h}).phoneListChange(name, add, remove)
		},
		Usage:   func() []usage.PlanLimits { return limits.Read(usage.DefaultSources()) },
		Hooks:   hooks,
		Name:    fleet.LocalName,
		Version: version,
	})
}

// waitingPR only reads what the watch has seen. An unexplained block
// needs a fresh observation after the grace period, not just an old timer.
func waitingPR(path, branch, pane string) *phone.PRSummary {
	v, ok := mergeWait.Load(path)
	if !ok {
		return nil
	}
	w := v.(mergeObservation)
	if w.branch != branch || w.pane != pane || w.block.next == "" ||
		w.at.Sub(w.since) < w.block.after || time.Since(w.at) > mergeWaitStale {
		return nil
	}
	return &phone.PRSummary{
		Number: w.number, URL: w.url, Head: w.head, Status: "open",
		Wait: &phone.MergeWait{Reason: sentence(w.block.reason), Next: w.block.next, Since: w.since},
	}
}

// sentence makes a reason a sentence of its own.
func sentence(reason string) string {
	first, n := utf8.DecodeRuneInString(reason)
	reason = string(unicode.ToUpper(first)) + reason[n:]
	if !strings.HasSuffix(reason, ".") {
		reason += "."
	}
	return reason
}

// nodeAPI is this machine's node API (see fleet.APIServer): what `hagos
// node info`, `list -o json --all` and `node events` print, files for new
// work, and the phone app's API, for the hubs that set this machine up.
func (a *app) nodeAPI(rm *phone.Server, tunnels *fleet.TunnelHub) *fleet.APIServer {
	looker := &mux.Snapshotter{}
	return fleet.NewAPIServer(fleet.APIDeps{
		Info: a.nodeInfo,
		Rows: func() ([]fleet.ListRow, error) {
			// Its own app value: handlers run next to the watch loop.
			return (&app{o: a.o, cfg: a.cfg, h: a.h, looker: looker}).listRows(true)
		},
		Events: func(ctx context.Context, emit func([]byte) error) error {
			return (&app{o: a.o, cfg: a.cfg, h: a.h, looker: looker}).nodeEventLines(ctx, emit)
		},
		Keep:        keepAttachments,
		Transcripts: transcripts.Handler(),
		Phone:       rm.Mux(),
		Taken:       a.takenNames,
		Claim: func(req fleet.ClaimRequest) (fleet.ClaimAnswer, error) {
			return (&app{o: a.o, cfg: a.cfg, h: a.h}).answerClaim(req)
		},
		Setup:   a.setupDeps(),
		Tunnels: tunnels,
		Listen:  a.cfg.APIListen,
	})
}

// tunnelClientDeps returns the local capabilities this machine exposes over an
// outbound tunnel to a hub that cannot reach it inbound.
func (a *app) tunnelClientDeps(apiSrv *fleet.APIServer) fleet.TunnelClientDeps {
	looker := &mux.Snapshotter{}
	return fleet.TunnelClientDeps{
		Events: func(ctx context.Context, emit func([]byte) error) error {
			return (&app{o: a.o, cfg: a.cfg, h: a.h, looker: looker}).nodeEventLines(ctx, emit)
		},
		Exec:       execTunnelHagos,
		APIHandler: apiSrv.LocalHandler(),
	}
}

// allowedTunnelEnv are the only environment variables a hub may set when
// running a command over a tunnel (never PATH, LD_PRELOAD, etc.).
var allowedTunnelEnv = map[string]bool{
	"HAGOS_PROTOCOL":      true,
	"HAGOS_MACHINE":       true,
	"HAGOS_BRANCH_PREFIX": true,
	"HAGOS_HERDR_SESSION": true,
}

func execTunnelHagos(ctx context.Context, args []string, env map[string]string, stdin []byte, stdout, stderr io.Writer) (int, error) {
	self, err := selfPath()
	if err != nil {
		return -1, err
	}
	cmd := exec.CommandContext(ctx, self, args...)
	cmdEnv := slices.Clone(os.Environ())
	for k, v := range env {
		if !allowedTunnelEnv[k] {
			continue
		}
		prefix := k + "="
		cmdEnv = slices.DeleteFunc(cmdEnv, func(kv string) bool { return strings.HasPrefix(kv, prefix) })
		cmdEnv = append(cmdEnv, prefix+v)
	}
	cmd.Env = cmdEnv
	if len(stdin) > 0 {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		if ee, ok := errors.AsType[*exec.ExitError](err); ok {
			return ee.ExitCode(), nil
		}
		return -1, err
	}
	return 0, nil
}

// attachNoteStart is how attachNote starts (see splitTask).
const attachNoteStart = "These files belong to the task. Look at them first: "

// attachNote is what a new agent's prompt says about the --attach files.
func (a *app) attachNote(dir string) string {
	rels := phone.AttachFiles(dir, a.o.attach)
	if len(rels) == 0 {
		return ""
	}
	return "\n\n" + attachNoteStart + strings.Join(rels, ", ")
}

// hagos phone puts the phone app on your tailnet; hagos phone off
// takes it off.
func (a *app) phone(args []string) error {
	if len(args) == 1 && args[0] == "off" {
		if err := unserve(phone.TailPort); err != nil {
			return fmt.Errorf("the phone app is still on your tailnet: %w", err)
		}
		// The next hagos phone makes a new key.
		if err := phone.RemovePathKey(); err != nil {
			fmt.Fprintf(os.Stderr, "! %v\n", err)
		}
		fmt.Println("The phone app is off your tailnet. Existing push subscriptions stay active.")
		return nil
	}
	if len(args) > 0 {
		return errors.New("usage: hagos phone [off | apns | voice]")
	}
	host, err := tailnetName()
	if err != nil {
		return err
	}
	if err := servePhone(); err != nil {
		return err
	}
	url := fmt.Sprintf("https://%s:%d", host, phone.TailPort)
	fmt.Printf("The phone app is on your tailnet at\n\n  %s\n\n%s\n", url, terminalQR(url))
	fmt.Println("With Tailscale on, open the URL in your browser or scan the code in Hagos for iOS.")
	fmt.Println("In Safari, choose Share → Add to Home Screen. On a BOOX, choose ⋯ → Theme → E Ink.")
	fmt.Println("Only your own Tailscale user gets in. Turn it off with: hagos phone off")
	if !watchServiceRunning() {
		fmt.Println("\n! The watch service runs the app, and it is not running. Start it with: hagos watch --install")
	}
	fmt.Printf(`
To start work from the share sheet (Linear, Sentry, Safari) or Siri, make a
Shortcut: "Receive text and URLs from Share Sheet", then "Get Contents of URL"
with %s/api/start, method POST, request body JSON with
text = Shortcut Input (add repo = <name> to pick the repo), then
"Show Result". The Mac answers with what it starts.
`, url)
	return nil
}

// phoneTarget is where tailscale serve sends the phone app's requests: the
// watch service, under the path key (see internal/phone/pathkey.go).
func phoneTarget(key string) string {
	return fmt.Sprintf("http://127.0.0.1:%d/%s", phone.LocalPort, key)
}

// servePhone puts the phone app on the tailnet with tailscale serve.
func servePhone() error {
	key, err := phone.MakePathKey()
	if err != nil {
		return fmt.Errorf("the phone app's key: %w", err)
	}
	out, err := exec.Command("tailscale", "serve", "--bg", "--yes", fmt.Sprintf("--https=%d", phone.TailPort), phoneTarget(key)).CombinedOutput()
	if err != nil {
		return fmt.Errorf("tailscale serve failed: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// phoneServeTarget is where tailscale serve sends the phone app's port on
// host (this Mac's tailnet name), or "" when it serves no app there.
func phoneServeTarget(host string) string {
	out, err := exec.Command("tailscale", "serve", "status", "--json").Output()
	if err != nil {
		return ""
	}
	var cfg struct {
		Web map[string]struct {
			Handlers map[string]struct {
				Proxy string `json:"Proxy"`
			} `json:"Handlers"`
		} `json:"Web"`
	}
	if json.Unmarshal(out, &cfg) != nil {
		return ""
	}
	return cfg.Web[fmt.Sprintf("%s:%d", host, phone.TailPort)].Handlers["/"].Proxy
}

// movePhoneServe is for a phone app put on the tailnet by an older Hagos:
// tailscale serve sends it to the watch service without the path key, and
// the app does not answer that. It runs tailscale serve again with the key,
// so the app on your phone keeps working. Only this Mac's current name
// counts: tailscale serve keeps entries for names it had before, also after
// hagos phone off, and those must not turn the app on again.
func movePhoneServe() {
	host, err := tailnetName()
	if err != nil {
		return
	}
	if strings.TrimSuffix(phoneServeTarget(host), "/") != fmt.Sprintf("http://127.0.0.1:%d", phone.LocalPort) {
		return
	}
	if err := servePhone(); err != nil {
		fmt.Fprintf(os.Stderr, "phone app: %v; hagos phone sets it up again\n", err)
		return
	}
	fmt.Println("phone app: tailscale serve now sends it to the watch service with its key")
}

func phoneAPNS(args []string) error {
	const usage = `hagos phone apns --env production|sandbox --key-id KEY_ID --team-id TEAM_ID [--bundle-id dev.hagos.ios] AuthKey.p8
hagos phone apns off --env production|sandbox
Use production for TestFlight and sandbox for development. Run on each trusted hub.`
	off := len(args) > 0 && args[0] == "off"
	if off {
		args = args[1:]
	}
	var c phone.APNSConfig
	fs := flag.NewFlagSet("phone apns", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&c.Env, "env", "", "APNs environment")
	if !off {
		fs.StringVar(&c.KeyID, "key-id", "", "Apple key ID")
		fs.StringVar(&c.TeamID, "team-id", "", "Apple team ID")
		fs.StringVar(&c.BundleID, "bundle-id", "dev.hagos.ios", "iOS app identifier")
	}
	if err := fs.Parse(args); errors.Is(err, flag.ErrHelp) {
		fmt.Println(usage)
		return nil
	} else if err != nil {
		return fmt.Errorf("%w\n%s", err, usage)
	}
	if off && fs.NArg() == 0 {
		if err := phone.DisableAPNS(c.Env); err != nil {
			return err
		}
		fmt.Printf("APNs %s is off. Registrations stay on this hub.\n", c.Env)
		return nil
	}
	if off || fs.NArg() != 1 || c.Env == "" || c.KeyID == "" || c.TeamID == "" {
		return errors.New(usage)
	}
	data, err := os.ReadFile(fs.Arg(0))
	if err != nil {
		return err
	}
	c.PEM = string(data)
	if err := phone.InstallAPNS(c); err != nil {
		return err
	}
	fmt.Printf("APNs %s is configured for %s. In Hagos, open Hubs and tap the bell next to this hub.\n", c.Env, c.BundleID)
	return nil
}

// phoneRepoChoices previews a start without running plugins, creating
// jobs or saving attachments. Use the same argument split as /api/start.
func phoneRepoChoices(text string) (phone.RepoChoices, error) {
	var out phone.RepoChoices
	args, err := phone.StartArgs(text, "", "", "", "", false, isNonPromptWord, subcommands)
	if err != nil {
		return out, err
	}
	cfg, err := config.Load(nil)
	if err != nil {
		return out, err
	}
	task := parseTask(args[slices.Index(args, "--")+1:], "", cfg)
	repos := config.WorkRepos(cfg)
	counts := map[string]int{}
	for _, kr := range repos {
		counts[git.OwnerName(kr.Path)]++
	}
	out.Repos = []string{}
	for name, n := range counts {
		if n == 1 {
			out.Repos = append(out.Repos, name)
		}
	}
	slices.Sort(out.Repos)

	owners, reason, err := matchRepos(cfg, repos, task)
	switch {
	case err != nil:
		out.Reason = err.Error()
	case len(owners) == 1:
		out.Repo, out.Reason = git.OwnerName(owners[0].Path), "Matched "+reason
	case len(owners) > 1:
		out.Reason = "More than one repo owns this issue."
	case task.Kind == "link":
		out.Reason = "Pick a repo. Links are opened only when you start work."
	default:
		for _, kr := range repos {
			if kr.Name == cfg.DefaultRepo {
				if out.Repo != "" {
					out.Repo, out.Reason = "", "More than one repo has the default name."
					break
				}
				out.Repo, out.Reason = git.OwnerName(kr.Path), "Hub default"
			}
		}
	}
	if out.Repo != "" && counts[out.Repo] != 1 {
		out.Repo, out.Reason = "", "More than one checkout has the same name."
	}
	return out, nil
}
