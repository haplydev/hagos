package main

import (
	"context"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/devenv"
	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/mux"
	"github.com/haplydev/hagos/internal/phone"
	"github.com/haplydev/hagos/internal/proxy"
	"github.com/haplydev/hagos/internal/usage"
)

const (
	watchLabel    = "dev.hagos.watch"
	watchInterval = 2 * time.Second
)

// launchAgentAdapter implements usage.LaunchAgent via package main's launchd helpers.
type launchAgentAdapter struct{}

func (launchAgentAdapter) Install(plist, label string, args []string, env map[string]string, logPath string, throttle int, restart bool) error {
	return installLaunchAgent(plist, label, args, env, logPath, throttle, restart)
}

func (launchAgentAdapter) Bootout(label string) {
	bootoutLaunchAgent(label)
}

// routeCache discovers open herdr worktree workspaces whose repo has a
// web_port configured and whose env file sets it.
type routeCache struct {
	global  config.Config            // home config, to find repos (repos_dirs)
	configs map[string]config.Config // by checkout
	repos   []config.KnownRepo       // repos with a web_port, for main.<repo>.local
	loaded  time.Time
}

// configFor is the config of a checkout of the repo at root.
func (c *routeCache) configFor(root, checkout string) config.Config {
	cfg, ok := c.configs[checkout]
	if !ok {
		cfg = (&app{}).cfgFor(&git.Repo{Primary: root, Checkout: checkout, Name: filepath.Base(root)})
		c.configs[checkout] = cfg
	}
	return cfg
}

func (c *routeCache) routes(wss []mux.Workspace, agents []mux.Agent) map[string]proxy.Route {
	agentByWS := map[string]string{}
	for _, ag := range agents {
		agentByWS[ag.WorkspaceID] = ag.AgentStatus
	}
	if time.Since(c.loaded) > 30*time.Second {
		c.configs, c.loaded, c.repos = map[string]config.Config{}, time.Now(), nil
		for _, kr := range config.KnownRepos(c.global) {
			if c.configFor(kr.Path, kr.Path).WebPort != "" {
				c.repos = append(c.repos, kr)
			}
		}
	}
	routes := map[string]proxy.Route{}

	// main.<repo>.local: the main checkout, on the port it uses (its env
	// file, else the configured base port, which is what main runs on).
	for _, kr := range c.repos {
		cfg := c.configFor(kr.Path, kr.Path)
		port, err := strconv.Atoi(devenv.ReadEnv(filepath.Join(kr.Path, cfg.EnvFile))[cfg.WebPort])
		if err != nil {
			if port = cfg.Ports[cfg.WebPort]; port == 0 {
				continue
			}
		}
		repo := filepath.Base(kr.Path)
		host := config.MainHostName(repo)
		routes[host] = proxy.Route{Host: host, Name: "main", Repo: repo, Path: kr.Path, Port: port, Localhost: cfg.ProxyLocalhost,
			HTTPS: cfg.HTTPS, HTTPSPort: cfg.HTTPSPort}
		index := config.Slugify(repo, 30) + ".local"
		routes[index] = proxy.Route{Host: index, Repo: repo, Index: true, HTTPS: cfg.HTTPS, HTTPSPort: cfg.HTTPSPort}
	}

	for _, w := range wss {
		if w.Worktree == nil || !w.Worktree.IsLinked {
			continue
		}
		root := w.Worktree.RepoRoot
		path := w.Worktree.CheckoutPath
		cfg := c.configFor(root, path)
		if cfg.WebPort == "" {
			continue
		}
		port, err := strconv.Atoi(devenv.ReadEnv(filepath.Join(path, cfg.EnvFile))[cfg.WebPort])
		if err != nil {
			continue
		}
		repo := filepath.Base(root)
		host := config.HostName(repo, path)
		if _, taken := routes[host]; taken {
			continue // a worktree named "main" does not replace the main checkout
		}
		routes[host] = proxy.Route{Host: host, Name: filepath.Base(path), Repo: repo, Path: path, Port: port,
			Agent: agentByWS[w.WorkspaceID], Localhost: cfg.ProxyLocalhost, HTTPS: cfg.HTTPS, HTTPSPort: cfg.HTTPSPort, Pick: true}
		index := config.Slugify(repo, 30) + ".local"
		routes[index] = proxy.Route{Host: index, Repo: repo, Index: true, HTTPS: cfg.HTTPS, HTTPSPort: cfg.HTTPSPort}
	}

	// variants.<repo>.local: the page of the repo's hagos variants, while
	// it has some. A worktree called variants keeps its name.
	for slug := range variantRepos() {
		index, ok := routes[slug+".local"]
		host := variantsHost(slug)
		if _, taken := routes[host]; !ok || taken {
			continue
		}
		routes[host] = proxy.Route{Host: host, Repo: index.Repo, Variants: true, HTTPS: index.HTTPS, HTTPSPort: index.HTTPSPort}
	}
	return routes
}

// watchServiceRunning tells whether some `hagos watch` holds the lock.
func watchServiceRunning() bool {
	unlock, err := watchLock()
	if err != nil {
		return true
	}
	unlock()
	return false
}

// watch polls herdr and sends a macOS notification when an agent needs input
// or finishes a turn. Polling is simple and picks up new agents for free;
// herdr's event subscriptions are per pane.
func (a *app) watch() error {
	switch {
	case a.o.install:
		return installWatch()
	case a.o.uninstall:
		return uninstallWatch()
	case a.o.trust:
		return proxy.TrustCA()
	case a.o.untrust:
		return proxy.UntrustCA()
	}

	unlock, err := watchLock()
	if err != nil {
		return err
	}
	defer unlock()
	fmt.Println("hagos watch: notifying when agents need you or finish (Ctrl-C to stop)")

	rt := proxy.NewRouter()
	rt.BranchOf = func(dir string) string {
		if r, err := git.Find(dir); err == nil {
			return r.Branch
		}
		return ""
	}
	// The element picker on a worktree's app sends its notes to the agent.
	rt.Pick = a.takePicks
	// The page of hagos variants shows what the loop below saw last.
	var last atomic.Pointer[watchLook] // what the loop below saw last
	rt.Variants = (&variantsPage{a: a, look: last.Load, notify: func(title, body string) { notify(title, body, "Glass", "") }}).ServeRoute
	// Local names are for the Mac you sit at. A Linux server has no browser
	// and cannot listen on port 80 as you.
	if runtime.GOOS == "darwin" {
		rt.Serve(a.cfg.ProxyPort)
		if ca, err := proxy.LoadOrCreateCA(); err != nil {
			fmt.Fprintf(os.Stderr, "no https: %v\n", err)
		} else {
			rt.ServeTLS(a.cfg.HTTPSPort, ca)
			_ = proxy.WriteCABundle() // follows macOS root certificate updates
		}
	}
	fw := fleet.NewWatch()
	// The phone app shows the agents of the other machines too. Next to
	// it, the hooks other programs call: a deploy tool's deploys.
	deploys := newDeployRunner()
	eventsWatch := newEventWatcher()
	a.prs = eventsWatch.prs
	rm := newPhoneServer(a, fw.Online, newDeployHook(a.cfg, deploys).handler())
	// On a share, only you get the element picker, as with the phone app.
	rt.Owner = rm.OwnerLogin
	if runtime.GOOS == "darwin" {
		// The key the Mac app sends to use the API (phone.MakeMacKey).
		if _, err := phone.MakeMacKey(); err != nil {
			fmt.Fprintf(os.Stderr, "mac app key: %v\n", err)
		}
	}
	rm.Serve()
	go movePhoneServe()
	fw.Start(a.cfg)
	rn := fleet.NewRemoteNotifier(fleet.NotifyCallbacks{
		AgentEvent: agentEvent,
		Quiet:      func(wt fleet.RemoteWorktree) bool { return leadHears(wt.Task) },
		Phone:      phone.NotifyAgent,
		EmitNotify: func(title, body string) {
			emitEvent(pluginEvent{Type: "notify", Title: title, Body: body})
		},
		Notify:   notifyDesktop,
		UserAway: fleet.DefaultUserAway,
	})
	plugins := newPluginRunner(a, rm)

	// A signal ends the loops below; then watch waits for what still runs
	// and stops its child processes, and returns.
	ctx, stopSignals := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stopSignals()
	defer func() {
		stopSignals() // a second Ctrl-C stops at once
		fmt.Printf("%s  stopping\n", time.Now().Format("15:04:05"))
		mergeCommands.close()
		if !background.wait(shutdownWait) {
			fmt.Printf("%s  work still runs after %s; stopping anyway\n", time.Now().Format("15:04:05"), shutdownWait)
		}
		rt.Stop()
		var children workGroup
		children.Go(plugins.stopAll)
		children.Go(fw.Stop)
		if !children.wait(shutdownWait / 2) {
			fmt.Printf("%s  plugins or ssh to other machines did not stop in time\n", time.Now().Format("15:04:05"))
		}
		if restartWanted.Load() {
			execSelf() // a new build from the hub; returns only when it could not
		}
	}()

	// The node API, for the hubs that set this machine up (none: off).
	apiSrv := a.nodeAPI(rm, fw.Tunnels())
	goSafe("node API", func() { apiSrv.Serve(ctx) })
	// Outbound tunnels, for hubs that cannot reach this machine inbound.
	goSafe("tunnels", func() { a.watchTunnels(ctx, apiSrv) })
	// What the watch knows of the other machines, for list, name lookups
	// and placement here.
	goSafe("fleet view", func() {
		if err := fw.ServeView(ctx); err != nil {
			fmt.Printf("%s  %v\n", time.Now().Format("15:04:05"), err)
		}
	})
	deploys.start(ctx)

	if seesUnseen(a.h) {
		// Auto gc right after a PR ends. Not with Rex: it does not tell
		// if you have seen the agent's last reply, so there only the
		// hourly run removes, as it did before.
		eventsWatch.gc = a.autoGC
	}
	reviews := newReviewQueue()
	a.watchParts(ctx, &last, reviews, rt, fw, plugins, eventsWatch)
	every(ctx, "checks of the default branch", mainTick, newMainWatch(a, rm).tick)

	type state struct {
		status string
		since  time.Time // when the status last changed
	}
	prev := map[string]state{}
	since := map[string]time.Time{}
	first := true
	looker := &mux.Snapshotter{
		OnFallback: func(err error) {
			logf("%v: asking herdr one thing at a time (a newer herdr does it in one call)", err)
		},
	}
	timer := time.NewTimer(0)
	defer timer.Stop()
	for tick := 0; ; tick++ {
		select {
		case <-ctx.Done():
			return nil
		case <-timer.C:
		}
		runSafe("watch loop", func() {
			rn.Tick(fw.Snapshot())
			look, err := looker.Look(a.h)
			if err != nil {
				if tick%30 == 0 {
					a.ensureHerdrServer()
				}
				return // herdr may be restarting; try again
			}
			agents, wss := look.Agents, look.Workspaces
			rm.Screens().Follow(agents)
			labels := map[string]string{}
			byWS := map[string]mux.Workspace{}
			for _, w := range wss {
				labels[w.WorkspaceID] = w.Label
				byWS[w.WorkspaceID] = w
			}
			a.destroyRequested(wss)
			reviewTabs := reviewTabsOf(look.Tabs)
			live := map[string]bool{}
			for _, ag := range agents {
				key := ag.PaneID + "|" + ag.Kind
				live[key] = true
				old, seen := prev[key]
				if !seen || old.status != ag.AgentStatus {
					prev[key] = state{ag.AgentStatus, time.Now()}
				}
				since[key] = prev[key].since
				if first || !seen {
					continue
				}
				// A reviewer finishing gets its own notification with the
				// result, from the reviews part: it reads the review file and
				// may hand the findings to the author.
				if reviewTabs[ag.TabID] && old.status == "working" && (ag.AgentStatus == "done" || ag.AgentStatus == "idle") {
					if w, ok := byWS[ag.WorkspaceID]; ok && w.Worktree != nil {
						pane := reviewAuthorPane(ag.WorkspaceID, agents, reviewTabs)
						reviews.add(w, config.FirstNonEmpty(labels[ag.WorkspaceID], ag.Name), pane)
					}
					continue
				}
				// An agent that just asked to be destroyed is not "done" for you.
				if w, ok := byWS[ag.WorkspaceID]; ok && w.Worktree != nil {
					if _, err := os.Stat(filepath.Join(w.Worktree.CheckoutPath, destroyRequestFile)); err == nil {
						continue
					}
				}
				title, sound, ok := fleet.Notification(old.status, ag.AgentStatus)
				if !ok {
					continue
				}
				if w, ok := byWS[ag.WorkspaceID]; ok && w.Worktree != nil && fleet.AgentEventType(old.status, ag.AgentStatus) == "done" &&
					planReady(ag.Kind, w.Worktree.CheckoutPath) {
					title = fleet.PlanReadyTitle
				}
				name := config.FirstNonEmpty(labels[ag.WorkspaceID], ag.Name)
				tell := func() {
					// herdr marks the focused pane even when nobody looks at herdr, so
					// only skip when the terminal is also the app in front.
					if ag.Focused && terminalInFront() {
						return
					}
					body := describeAgent(ag) + " · " + ag.Kind
					fmt.Printf("%s  %s %s (%s)\n", time.Now().Format("15:04:05"), name, title, body)
					// A blocked reviewer can be answered only on the desktop.
					if event := fleet.PhoneEvent(old.status, ag.AgentStatus, title, reviewTabs[ag.TabID]); event != "" {
						phone.NotifyAgent(event, ag.PaneID, name+" "+title, body)
					}
					notifyDesktop(name+" "+title, body, sound, ag.Name)
				}

				// Not for a reviewer: the event is about the agent that does the
				// work. On its own goroutine: it reads the worktrees and the
				// session log, and the notification should not wait for that.
				if w, ok := byWS[ag.WorkspaceID]; ok && w.Worktree != nil && !reviewTabs[ag.TabID] {
					typ, path, kind := fleet.AgentEventType(old.status, ag.AgentStatus), w.Worktree.CheckoutPath, ag.Kind
					if typ == "done" && leadHears(readTaskJSON(path)) {
						// Its lead gets the event, so you are told only when
						// there was none.
						goSafe("agent event", func() {
							if leadHears(a.localAgentEvent(typ, path, kind)) {
								logf("%s %s: its lead is told, not you", name, title)
								return
							}
							tell()
						})
						continue
					}
					goSafe("agent event", func() { a.localAgentEvent(typ, path, kind) })
				}
				tell()
			}
			for key := range prev {
				if !live[key] {
					delete(prev, key)
					delete(since, key)
				}
			}
			last.Store(&watchLook{wss: wss, agents: agents, tabs: look.Tabs, reviewTabs: reviewTabs, since: maps.Clone(since), at: time.Now()})
			first = false
		})
		timer.Reset(watchInterval)
	}
}

// watchParts starts the parts of the watch service that run beside its
// loop, each on its own goroutine with its own pace, until ctx is done. They
// work on what the loop saw last (last), and wait for its first look.
func (a *app) watchParts(ctx context.Context, last *atomic.Pointer[watchLook], reviews *reviewQueue,
	rt *proxy.Router, fw *fleet.Watch, plugins *pluginRunner, eventsWatch *eventWatcher) {
	// with runs fn with what the loop saw last, unless that is stale.
	with := func(fn func(l *watchLook)) func() {
		return func() {
			if l := last.Load(); l != nil && time.Since(l.at) < lookStale {
				fn(l)
			}
		}
	}
	slow := autoReviewTick * watchInterval

	// The local names: on their own, so a slow part never holds up the
	// proxy's routes.
	cache := &routeCache{global: a.cfg}
	// The names of other machines follow them also while herdr here does
	// not answer; this machine's stay as herdr last had them.
	every(ctx, "local names", watchInterval, func() {
		l := last.Load()
		if l == nil {
			return
		}
		routes := fw.Routes(a.cfg.HTTPSPort)
		// this machine's own names win
		maps.Copy(routes, cache.routes(l.wss, l.agents))
		rt.Update(routes)
	})

	// Reviews: finished ones when they finish, auto review and the diff
	// bases in between. One goroutine, so a finished review is handled once.
	finished := func() {
		for _, r := range reviews.take() {
			runSafe("review finished", func() { a.reviewFinished(r.w, r.label, r.pane) })
		}
	}
	everyOr(ctx, "reviews", slow, reviews.wake, finished, with(func(l *watchLook) {
		// The loop queues a finished review before it stores the look that
		// shows it, so handle the queue first: else autoReview sees Pending
		// and handles it, and the wake handles it a second time.
		finished()
		a.autoReview(l.wss, l.agents, l.reviewTabs, l.since)
		a.updateDiffBases(l.wss)
	}))

	every(ctx, "unpushed marks", slow, with(func(l *watchLook) {
		a.markUnpushed(l.wss, l.agents, l.tabs, l.reviewTabs)
	}))

	loops := newLoopRunner(a)
	queue := &queueRunner{a: a}
	queue.pools = newPoolRunner(a, queue, fw)
	every(ctx, "loops", slow, with(func(l *watchLook) {
		loops.Tick(l.wss, l.agents)
		queue.tick() // starts on its own goroutine
	}))
	// What the pools made: deleted when idle, or when it did not come up.
	every(ctx, "pools", poolTick, queue.pools.tick)

	every(ctx, "plugins", slow, plugins.tick)
	// hagos variants: when all of a set are done, start their apps and say
	// where to pick.
	every(ctx, "variants", slow, with(newVariantsWatcher(a).tick))
	every(ctx, "events", slow, func() { eventsWatch.tick(a.cfg, fw.Snapshot()) })
	// What happened to the pieces of a workstream goes to its lead.
	every(ctx, "workstreams", slow, with(newNewsWatcher(a, fw.Snapshot).tick))
	every(ctx, "PR feedback", feedbackTick*watchInterval, with(func(l *watchLook) {
		a.prFeedback(l.wss, last.Load) // it reads on its own goroutine
	}))
	every(ctx, "lost checks", rerunTick, a.rerunLost)
	every(ctx, "auto gc", autoGCTick*watchInterval, func() {
		a.autoGC(nil) // all of it, also what the fast path cannot see
	})
	// A member takes its hub's config, tokens and build by itself.
	every(ctx, "hub setup", hubSetupTick, (&hubSync{}).tick)
	// A machine the hub forgets when it is away pushes its work to origin.
	every(ctx, "wip", wipTick, (&wipWatch{}).tick)
	every(ctx, "left shares", slow, (&leftShares{}).tick)
	idle := &idleShares{a: a, used: rt.Used, start: time.Now()}
	every(ctx, "idle shares", slow, with(func(l *watchLook) { idle.tick(l, time.Now()) }))
	every(ctx, "releases", releaseRetry, (&releaseWatch{}).tick)
	// Which repos use each other, for the list of hagos workstream.
	packages := &packagesWatch{a: a}
	goSafe("repo packages", func() {
		tick := func() { packages.tick(ctx) }
		runSafe("repo packages", tick)
		every(ctx, "repo packages", packagesTick, tick)
	})
	// Every agent session log, kept for good: this machine's, and on a
	// hub its machines'. The first sync runs right away; it copies all.
	local := transcriptLog{}
	goSafe("transcripts", func() {
		runSafe("transcripts", local.syncTranscripts)
		every(ctx, "transcripts", transcriptTick, local.syncTranscripts)
	})
	fleetLog := transcriptLog{}
	every(ctx, "fleet transcripts", transcriptPullTick, func() { fleetLog.pullTranscripts(fw) })
}

// localAgentEvent sends the blocked or done event of an agent on this
// machine, when it is in a worktree Hagos made. It gives the task the event
// has, or nil when none is in the log.
func (a *app) localAgentEvent(typ, path, kind string) *fleet.EventTask {
	if typ == "" {
		return nil
	}
	list, _ := localWorktrees(a.cfg)
	wt, ok := fleet.WorktreeOf(list, path, "")
	if !ok {
		return nil
	}
	// The list is up to 15 seconds old, and the turn that just ended is
	// what cost the most.
	costs := usage.LoadCostCache()
	if usd, ok := costs.WorktreeCost(wt.Path); ok {
		wt.CostUSD = config.RoundUSD(usd)
	}
	costs.Save()
	if !agentEvent(typ, fleet.LocalName(), wt, kind) {
		return nil
	}
	return wt.Task
}

func terminalInFront() bool {
	app := config.Getenv("HAGOS_TERMINAL_APP")
	if app == "" {
		return false
	}
	asn, err := exec.Command("lsappinfo", "front").Output()
	if err != nil {
		return false
	}
	out, err := exec.Command("lsappinfo", "info", "-only", "bundleid", strings.TrimSpace(string(asn))).Output()
	return err == nil && strings.Contains(string(out), `"`+app+`"`)
}

// describeAgent gives "myapp · you/eng-123" style context.
func describeAgent(ag mux.Agent) string {
	r, err := git.Find(ag.Cwd)
	if err != nil {
		return config.Tilde(ag.Cwd)
	}
	return r.Name + " · " + config.OrDash(r.Branch)
}

// notify shows a macOS notification. With terminal-notifier, clicking it
// focuses the agent in herdr and brings the terminal forward.
func notify(title, body, sound, agent string) {
	printNotice(title, body)
	notifyPrinted(title, body, sound, agent)
}

// notifyPrinted is notify for a notice you printed already.
func notifyPrinted(title, body, sound, agent string) {
	phone.Notify(title, body)
	notifyDesktop(title, body, sound, agent)
}

// notifyAgent and notifyDesktop are also for a notice you printed already.
func notifyAgent(event, pane, title, body, sound, agent string) {
	phone.NotifyAgent(event, pane, title, body)
	notifyDesktop(title, body, sound, agent)
}

func notifyDesktop(title, body, sound, agent string) {
	emitEvent(pluginEvent{Type: "notify", Title: title, Body: body})
	var click []string
	if self, err := config.SelfPath(); err == nil && agent != "" {
		click = []string{"-execute", config.ShellQuote(self) + " go " + config.ShellQuote(agent)}
	}
	if app := config.Getenv("HAGOS_TERMINAL_APP"); app != "" {
		click = append(click, "-activate", app)
	}
	showNotice(title, body, sound, "hagos-"+agent, click)
}

// notifyLink is notifyPrinted for something to read: a tap on the Mac opens
// macURL (with terminal-notifier), and on the phone appPath in the phone app.
func notifyLink(title, body, sound, macURL, appPath string) {
	phone.NotifyURL(title, body, appPath)
	emitEvent(pluginEvent{Type: "notify", Title: title, Body: body})
	showNotice(title, body, sound, "hagos-link", []string{"-open", macURL})
}

// hasNotices says if this machine can show notifications (a variable for
// tests).
var hasNotices = runtime.GOOS == "darwin"

// printNotice prints a notice where it can't be shown.
func printNotice(title, body string) {
	if !hasNotices {
		fmt.Printf("%s  %s: %s\n", time.Now().Format("15:04:05"), title, body)
	}
}

// showNotice shows a notification on this Mac. click is what
// terminal-notifier does on a click.
func showNotice(title, body, sound, group string, click []string) {
	if !hasNotices {
		return
	}
	if tn, err := exec.LookPath("terminal-notifier"); err == nil {
		args := append([]string{"-title", "Hagos", "-subtitle", title, "-message", body,
			"-sound", sound, "-group", group}, click...)
		if exec.Command(tn, args...).Run() == nil {
			return
		}
	}
	script := fmt.Sprintf("display notification %s with title %s subtitle %s sound name %s",
		appleQuote(body), appleQuote("Hagos"), appleQuote(title), appleQuote(sound))
	_ = exec.Command("osascript", "-e", script).Run()
}

func appleQuote(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

// watchTunnels keeps one outbound tunnel open per hub in hubs.json that has
// Tunnel set, picking up joins and leaves while the watch runs.
func (a *app) watchTunnels(ctx context.Context, apiSrv *fleet.APIServer) {
	deps := a.tunnelClientDeps(apiSrv)
	type entry struct {
		key    string
		cancel context.CancelFunc
	}
	active := map[string]entry{}
	reconcile := func() {
		want := map[string]fleet.Hub{}
		for _, h := range fleet.LoadHubs() {
			if h.Tunnel && h.Addr != "" {
				want[h.ID] = h
			}
		}
		for id, e := range active {
			h, ok := want[id]
			key := h.Addr + "|" + h.Token
			if !ok || e.key != key {
				e.cancel()
				delete(active, id)
			}
		}
		for id, h := range want {
			if _, ok := active[id]; ok {
				continue
			}
			hctx, cancel := context.WithCancel(ctx)
			active[id] = entry{key: h.Addr + "|" + h.Token, cancel: cancel}
			hub := h
			goSafe("tunnel-"+hub.Name, func() { fleet.RunTunnel(hctx, hub, deps) })
		}
	}
	reconcile()
	t := time.NewTicker(10 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			for _, e := range active {
				e.cancel()
			}
			return
		case <-t.C:
			reconcile()
		}
	}
}

// watchLock makes sure only one watcher runs, so you never get the same
// notification twice.
func watchLock() (func(), error) {
	if err := os.MkdirAll(config.StateDir(), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(config.StateDir(), "watch.lock"), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, fmt.Errorf("watch is already running (see: hagos watch --uninstall to stop the background one)")
	}
	return func() { f.Close() }, nil
}

// ensureHerdrServer starts herdr's server when it is not running, on a
// machine nobody sits at: after a reboot nothing else would start it, and
// agents need it.
func (a *app) ensureHerdrServer() {
	if runtime.GOOS == "darwin" {
		return // the herdr app or a terminal starts it
	}
	h, ok := a.h.(mux.Herdr)
	if !ok {
		return // other backends start their own server
	}
	if h.Installed() != nil {
		fmt.Printf("%s  herdr is not on PATH (%s), so its server cannot be started\n", time.Now().Format("15:04:05"), os.Getenv("PATH"))
		return
	}
	if h.ServerRunning() {
		return
	}
	log, err := os.OpenFile(filepath.Join(config.LogDir(), "herdr-server.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer log.Close()
	cmd := exec.Command("herdr", "server") // runs in the foreground, so detach it
	cmd.Env = os.Environ()
	if h.Session != "" {
		cmd.Env = append(cmd.Env, "HERDR_SESSION="+h.Session) // herdr server reads the session from here
	}
	cmd.Stdout, cmd.Stderr = log, log
	cmd.Dir, _ = os.UserHomeDir()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if cmd.Start() == nil {
		fmt.Printf("%s  started the herdr server\n", time.Now().Format("15:04:05"))
		go func() { _ = cmd.Wait() }() // reap it if it stops
	}
}

// startLock is held while a start claims its worktree/branch and while it
// picks its port slot, so starts from the CLI, the phone app and hubs at the
// same time never collide on the same one.
func startLock() (func(), error) {
	if err := os.MkdirAll(config.StateDir(), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(config.StateDir(), "start.lock"), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, err
	}
	return func() { f.Close() }, nil
}

func plistPath() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, "Library", "LaunchAgents", watchLabel+".plist")
}

// installWatch registers a LaunchAgent that runs `hagos watch` at login
// and restarts it if it stops.
func installWatch() error {
	if runtime.GOOS == "linux" {
		return installSystemd()
	}
	self, err := config.SelfPath()
	if err != nil {
		return err
	}
	logPath := filepath.Join(config.LogDir(), "hagos-watch.log")
	env := map[string]string{"PATH": os.Getenv("PATH")}
	if app := config.FirstNonEmpty(config.Getenv("HAGOS_TERMINAL_APP"), os.Getenv("__CFBundleIdentifier")); app != "" {
		env["HAGOS_TERMINAL_APP"] = app
	}
	if err := installLaunchAgent(plistPath(), watchLabel, []string{self, "watch"}, env, logPath, 30, true); err != nil {
		return err
	}
	notify("watch is on", "You get a notification when an agent needs you or is done.", "Glass", "")
	fmt.Printf("Installed %s. It runs now and at every login.\nLog: %s\nStop it with: hagos watch --uninstall\n", config.Tilde(plistPath()), config.Tilde(logPath))
	return nil
}

// installLaunchAgent writes a LaunchAgent that runs args at login and again
// when it stops (after throttle seconds), and (re)starts it now. Without
// restart, one that runs with the same plist is left alone.
func installLaunchAgent(plist, label string, args []string, env map[string]string, logPath string, throttle int, restart bool) error {
	var argsXML strings.Builder
	for _, a := range args {
		fmt.Fprintf(&argsXML, "\t\t<string>%s</string>\n", xmlEscape(a))
	}
	var envXML strings.Builder
	for _, k := range config.SortedKeys(env) {
		fmt.Fprintf(&envXML, "\t\t<key>%s</key>\n\t\t<string>%s</string>\n", xmlEscape(k), xmlEscape(env[k]))
	}
	data := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>%s</string>
	<key>ProgramArguments</key>
	<array>
%s	</array>
	<key>EnvironmentVariables</key>
	<dict>
%s	</dict>
	<key>RunAtLoad</key>
	<true/>
	<key>KeepAlive</key>
	<true/>
	<key>ThrottleInterval</key>
	<integer>%d</integer>
	<key>StandardOutPath</key>
	<string>%s</string>
	<key>StandardErrorPath</key>
	<string>%s</string>
</dict>
</plist>
`, xmlEscape(label), argsXML.String(), envXML.String(), throttle, xmlEscape(logPath), xmlEscape(logPath))

	domain := fmt.Sprintf("gui/%d", os.Getuid())
	if old, err := os.ReadFile(plist); !restart && err == nil && string(old) == data &&
		exec.Command("launchctl", "print", domain+"/"+label).Run() == nil {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(plist), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(plist, []byte(data), 0o644); err != nil {
		return err
	}
	bootoutLaunchAgent(label)
	if out, err := exec.Command("launchctl", "bootstrap", domain, plist).CombinedOutput(); err != nil {
		return fmt.Errorf("launchctl bootstrap: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// bootoutLaunchAgent stops a LaunchAgent and waits until it is gone:
// bootout returns before that, and a bootstrap fails (error 5) while it is
// still there. 20 seconds at most: the watch service finishes running work
// first (shutdownWait), and launchd kills after 20 seconds.
func bootoutLaunchAgent(label string) {
	target := fmt.Sprintf("gui/%d/%s", os.Getuid(), label)
	_ = exec.Command("launchctl", "bootout", target).Run()
	for i := 0; i < 200 && exec.Command("launchctl", "print", target).Run() == nil; i++ {
		time.Sleep(100 * time.Millisecond)
	}
}

func uninstallWatch() error {
	if runtime.GOOS == "linux" {
		return uninstallSystemd()
	}
	bootoutLaunchAgent(watchLabel)
	if err := os.Remove(plistPath()); err != nil && !os.IsNotExist(err) {
		return err
	}
	fmt.Println("Stopped hagos watch and removed it from login.")
	return nil
}

const systemdUnit = "hagos-watch.service"

func systemdUnitPath() string {
	dir := os.Getenv("XDG_CONFIG_HOME")
	if dir == "" {
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, ".config")
	}
	return filepath.Join(dir, "systemd", "user", systemdUnit)
}

// installSystemd is installWatch on Linux: a systemd user service. KillMode
// process: a restart (every sync) must not take the herdr server it may have
// started, and with it every agent, along.
func installSystemd() error {
	self, err := config.SelfPath()
	if err != nil {
		return err
	}
	// Without linger the service stops when the ssh session ends, and
	// systemctl --user may not even reach your user manager. cloud-init
	// gives sudo without a password, so try it.
	if !lingerOn() {
		_ = exec.Command("sudo", "-n", "loginctl", "enable-linger", os.Getenv("USER")).Run()
		bus := fmt.Sprintf("/run/user/%d/bus", os.Getuid())
		for i := 0; i < 20 && !lingerOn(); i++ {
			time.Sleep(500 * time.Millisecond)
		}
		for range 20 {
			if _, err := os.Stat(bus); err == nil {
				break
			}
			time.Sleep(500 * time.Millisecond)
		}
		if !lingerOn() {
			return fmt.Errorf("your user services do not run without a login here. Run on %s: sudo loginctl enable-linger %s", fleet.LocalName(), os.Getenv("USER"))
		}
	}
	home, _ := os.UserHomeDir()
	env := fmt.Sprintf("Environment=%s\n", systemdQuote("PATH="+unitPATH(self, home, os.Getenv("PATH"))))
	if s := config.Getenv("HAGOS_HERDR_SESSION"); s != "" {
		env += fmt.Sprintf("Environment=%s\n", systemdQuote("HAGOS_HERDR_SESSION="+s))
	}
	unit := fmt.Sprintf(`[Unit]
Description=hagos watch: auto review, destroy requests, events for the hub
After=network-online.target

[Service]
ExecStart=%s watch
Restart=always
RestartSec=5
KillMode=process
%s
[Install]
WantedBy=default.target
`, systemdQuote(self), env)
	if err := os.MkdirAll(filepath.Dir(systemdUnitPath()), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(systemdUnitPath(), []byte(unit), 0o644); err != nil {
		return err
	}
	for _, args := range [][]string{{"daemon-reload"}, {"enable", systemdUnit}, {"restart", systemdUnit}} {
		if out, err := systemctl(args...).CombinedOutput(); err != nil {
			return fmt.Errorf("systemctl --user %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
		}
	}
	// A watch that stops at once (no herdr on its PATH, a broken config)
	// is restarted every few seconds by systemd: say so now, not "it runs".
	if err := waitRunning(3 * time.Second); err != nil {
		return err
	}
	fmt.Printf("Installed %s. It runs now and at every boot.\nLog: journalctl --user -u %s\n", config.Tilde(systemdUnitPath()), systemdUnit)
	return nil
}

// unitPATH is the PATH for the watch service. Not only the PATH of the
// shell that installs it: from plain ssh or cloud-init's runcmd that has
// no ~/.local/bin, and the watch would not find herdr. So Hagos' own
// folder and ~/.local/bin first, then the caller's, then the system's.
func unitPATH(self, home, callers string) string {
	dirs := []string{filepath.Dir(self)}
	if home != "" {
		dirs = append(dirs, filepath.Join(home, ".local", "bin"))
	}
	dirs = append(dirs, filepath.SplitList(callers)...)
	dirs = append(dirs, filepath.SplitList(systemPATH)...)
	var out []string
	for _, d := range dirs {
		if d != "" && !slices.Contains(out, d) {
			out = append(out, d)
		}
	}
	return strings.Join(out, string(filepath.ListSeparator))
}

// waitRunning waits for the watch service to run, and says why when it
// does not: systemd restarts one that stops, so "active" alone says little.
func waitRunning(within time.Duration) error {
	deadline := time.Now().Add(within)
	for {
		out, _ := systemctl("show", "-p", "SubState", "--value", systemdUnit).Output()
		state := strings.TrimSpace(string(out))
		if state == "running" {
			// Still running a moment later: it did not stop right after it started.
			time.Sleep(time.Second)
			if out, _ := systemctl("show", "-p", "SubState", "--value", systemdUnit).Output(); strings.TrimSpace(string(out)) == "running" {
				return nil
			}
		}
		if time.Now().After(deadline) {
			log, _ := exec.Command("journalctl", "--user", "-u", systemdUnit, "-n", "5", "--no-pager", "-o", "cat").Output()
			return fmt.Errorf("the watch service does not run (%s). Its log:\n%s\nSee all of it with: journalctl --user -u %s",
				config.FirstNonEmpty(state, "unknown"), strings.TrimSpace(string(log)), systemdUnit)
		}
		time.Sleep(250 * time.Millisecond)
	}
}

func uninstallSystemd() error {
	_ = systemctl("disable", "--now", systemdUnit).Run()
	if err := os.Remove(systemdUnitPath()); err != nil && !os.IsNotExist(err) {
		return err
	}
	_ = systemctl("daemon-reload").Run()
	fmt.Println("Stopped hagos watch and removed the service.")
	return nil
}

// systemctl runs systemctl --user. Some ssh logins do not set
// XDG_RUNTIME_DIR, and without it systemctl cannot find your user manager.
func systemctl(args ...string) *exec.Cmd {
	cmd := exec.Command("systemctl", append([]string{"--user"}, args...)...)
	cmd.Env = os.Environ()
	if os.Getenv("XDG_RUNTIME_DIR") == "" {
		dir := fmt.Sprintf("/run/user/%d", os.Getuid())
		if _, err := os.Stat(dir); err == nil {
			cmd.Env = append(cmd.Env, "XDG_RUNTIME_DIR="+dir)
		}
	}
	return cmd
}

// lingerOn tells whether your user services run without a login.
func lingerOn() bool {
	out, err := exec.Command("loginctl", "show-user", os.Getenv("USER"), "--property=Linger").Output()
	return err == nil && strings.TrimSpace(string(out)) == "Linger=yes"
}

func systemdQuote(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "%", "%%").Replace(s) + `"`
}

func xmlEscape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}
