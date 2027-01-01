package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/devenv"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/manifest"
	"github.com/haplydev/hagos/internal/workstream"
)

// hagos workstream dev (#367) runs the pieces of a workstream together before
// they are merged. An app gets the address of another piece where its config
// has {ws.api.url:...} (config.PieceURLs), and the packages of another piece
// packed as they would be published (workstreampack.go). Each piece has a
// record of what was done to it (config.StreamDev), and --stop puts it all
// back. Each step is saved before it is done, so a run that was killed can be
// stopped or run again too.

// streamDevWait is how long workstream dev waits for another one. The removal
// of a piece waits less, also for a share and for an app to start: the watch removes nothing else
// meanwhile.
var (
	streamDevWait    = 4 * time.Minute
	pieceRemovedWait = 30 * time.Second
)

var errStreamDevBusy = errors.New("another hagos workstream dev still runs; try again when it is done")

func streamDevLock(wait time.Duration) (func(), error) {
	return waitLock("workstream-dev.lock", wait, "Waiting for another hagos workstream dev to finish...", errStreamDevBusy)
}

// pieceOf names the piece of st. Pieces in two repos can have the same name.
func pieceOf(st config.StreamDev) string { return filepath.Base(st.Path) + " (" + st.Repo + ")" }

// devPiece is a piece that runs together with the others.
type devPiece struct {
	t     *target
	name  string
	files []manifest.Manifest
	makes map[string]bool  // the packages it makes
	st    config.StreamDev // what was done to it
	isNew bool             // it did not run together with the others before
	packs []config.Pack    // what was packed in it
}

// workstreamDev is hagos workstream dev: it starts the pieces of w, pointed at
// each other, and with --stop puts all back.
func (a *app) workstreamDev(w workstream.Workstream) error {
	if a.o.stop && a.o.pieces != "" {
		return errors.New("--stop stops all pieces that run together, so it takes no --pieces. To stop some, run hagos workstream dev with the others in --pieces")
	}
	unlock, err := streamDevLock(streamDevWait)
	if err != nil {
		return err
	}
	defer unlock()

	if a.o.stop {
		if len(config.StreamDevs(w.Name)) == 0 {
			fmt.Printf("The pieces of %s do not run together.\n", w.Name)
			return nil
		}
		return a.stopStreamDev(w.Name)
	}
	if w.Status() == workstream.Ended {
		return fmt.Errorf("%s has ended", w.Name)
	}

	look, err := a.lookAtWork(false)
	if err != nil {
		return err
	}
	pieces := look.pieces(w)
	chosen, skipped, err := choosePieces(w, pieces, a.o.pieces)
	if err != nil {
		return err
	}
	for _, why := range skipped {
		fmt.Println(why)
	}
	merged := mergedPieces(pieces, chosen)
	for _, st := range config.StreamDevs(w.Name) {
		if merged[config.CanonicalPath(st.Path)] {
			fmt.Printf("%s is merged, so it does not run with the others any more.\n", pieceOf(st))
		}
	}
	return a.runTogether(w, chosen, merged)
}

// mergedPieces are the worktrees here of pieces that are merged and not in
// chosen.
func mergedPieces(pieces, chosen []workstream.Piece) map[string]bool {
	merged := map[string]bool{}
	for _, p := range pieces {
		in := slices.ContainsFunc(chosen, func(c workstream.Piece) bool { return c.Path == p.Path })
		if p.Path != "" && !p.Open && p.PRState == "merged" && !in {
			merged[config.CanonicalPath(p.Path)] = true
		}
	}
	return merged
}

// choosePieces are the pieces of w to run: the ones in names (a,b), or all
// that are open and on this machine. skipped says why the others are not.
func choosePieces(w workstream.Workstream, pieces []workstream.Piece, names string) (chosen []workstream.Piece, skipped []string, err error) {
	var want []string
	for name := range strings.SplitSeq(names, ",") {
		if name = strings.TrimSpace(name); name != "" {
			want = append(want, name)
		}
	}
	if names != "" && len(want) == 0 {
		return nil, nil, errors.New("--pieces needs the names of pieces: --pieces shop-invites,api-invites")
	}

	var here []string
	for _, p := range pieces {
		named := slices.Contains(want, p.Name) && p.Name != ""
		if p.Path != "" {
			here = append(here, p.Name)
		}
		switch {
		case len(want) > 0 && !named:
		case p.Path != "" && (p.Open || named):
			chosen = append(chosen, p)
		case p.Machine != "" && (p.Open || named):
			skipped = append(skipped, fmt.Sprintf("Not with the others: %s. It is on another machine, and the apps here cannot reach it there.", pieceLabel(p)))
		case p.Open:
			skipped = append(skipped, fmt.Sprintf("Not with the others: %s. It has not started yet.", pieceLabel(p)))
		}
	}
	for _, name := range want {
		if !slices.ContainsFunc(pieces, func(p workstream.Piece) bool { return p.Name == name }) {
			return nil, nil, fmt.Errorf("%s has no piece called %s (here: %s)", w.Name, name, config.OrDash(strings.Join(here, ", ")))
		}
	}

	// An address, and a package, can come from one piece per repo only. The
	// one that runs already goes first.
	running := map[string]bool{}
	for _, st := range config.StreamDevs(w.Name) {
		running[config.CanonicalPath(st.Path)] = true
	}
	byRepo := map[string][]workstream.Piece{}
	for _, p := range chosen {
		byRepo[p.Repo] = append(byRepo[p.Repo], p)
	}
	for _, repo := range config.SortedKeys(byRepo) {
		same := byRepo[repo]
		if len(same) < 2 {
			continue
		}
		i := slices.IndexFunc(same, func(p workstream.Piece) bool { return running[config.CanonicalPath(p.Path)] })
		if i < 0 || len(want) > 0 {
			return nil, nil, fmt.Errorf("%s has more than one piece in %s: %s. Say which pieces to run: hagos workstream dev %s --pieces <piece>,<piece>", w.Name, repo, pieceNames(same), w.Name)
		}
		keep := same[i].Path
		for _, p := range same {
			if p.Path != keep {
				skipped = append(skipped, fmt.Sprintf("Not with the others: %s. %s runs already, and there can be one per repo. Choose with --pieces.", pieceLabel(p), same[i].Name))
			}
		}
		chosen = slices.DeleteFunc(chosen, func(p workstream.Piece) bool { return p.Repo == repo && p.Path != keep })
	}

	if len(chosen) == 0 {
		return nil, nil, errors.New(strings.Join(append(skipped, w.Name+" has no open piece on this machine to run"), "\n"))
	}
	return chosen, skipped, nil
}

// pieceTarget is the piece at path, with its ports also when the config does
// not name them.
func (a *app) pieceTarget(path string) (*target, error) {
	t, err := a.resolve(path)
	if err != nil {
		return nil, err
	}
	if !t.cfg.PortsSet {
		t.cfg.Ports = devenv.DetectPorts(t.repo, t.cfg)
	}
	return t, nil
}

// runTogether runs the pieces chosen of w together. When it fails the first
// time, nothing of it is left. When they ran already, the ones from before
// stay as they are. merged are the worktrees of pieces that are merged, and do
// not run.
func (a *app) runTogether(w workstream.Workstream, chosen []workstream.Piece, merged map[string]bool) error {
	ctx, stopSignals := shareSignals()
	defer stopSignals()

	var all []*devPiece
	for _, p := range chosen {
		d, err := a.newDevPiece(ctx, w, p)
		if err != nil {
			return err
		}
		all = append(all, d)
	}
	if err := a.dropOthers(w.Name, all); err != nil {
		return err
	}
	all, circle := packFirst(all)
	for _, line := range circle {
		fmt.Println(line)
	}
	if err := os.MkdirAll(packsDir(w.Name), 0o700); err != nil {
		return err
	}

	err := a.startTogether(ctx, all, merged)
	if err != nil {
		return a.undoTogether(w, all, err)
	}
	removeOldPacks(w.Name)
	a.printTogether(w, all)
	return nil
}

func (a *app) newDevPiece(ctx context.Context, w workstream.Workstream, p workstream.Piece) (*devPiece, error) {
	t, err := a.pieceTarget(p.Path)
	if err != nil {
		return nil, err
	}
	files, err := packageFiles(ctx, t.path)
	if err != nil {
		return nil, fmt.Errorf("the package.json files of %s: %w", p.Name, err)
	}
	d := &devPiece{t: t, name: filepath.Base(t.path), files: files}
	d.makes, _ = packagesIn(files)

	st, ok := config.LoadStreamDev(t.path)
	switch {
	case ok && st.Stream != w.Name:
		return nil, fmt.Errorf("%s runs together with the pieces of %s; stop that first: hagos workstream dev %s --stop", d.name, st.Stream, st.Stream)
	case ok:
		d.st = st
	default:
		d.isNew = true
		d.st = config.StreamDev{Path: t.path, Stream: w.Name, Repo: t.repo.Name}
	}
	return d, nil
}

// dropOthers puts back the pieces that ran together before, and are not in
// all now.
func (a *app) dropOthers(stream string, all []*devPiece) error {
	for _, st := range config.StreamDevs(stream) {
		if slices.ContainsFunc(all, func(d *devPiece) bool { return config.SamePath(d.t.path, st.Path) }) {
			continue
		}
		if err := a.putBack(st); err != nil {
			return err
		}
	}
	return nil
}

// usedFrom are the packages of other that d uses itself.
func (d *devPiece) usedFrom(other *devPiece) []string {
	if d == other {
		return nil
	}
	return directUses(d.files, config.SortedKeys(other.makes))
}

// packFirst puts each piece after the ones whose packages it uses. Of pieces
// that use each other, circle says which one gets the published package.
func packFirst(all []*devPiece) (order []*devPiece, circle []string) {
	const visiting, done = 1, 2
	state := map[*devPiece]int{}
	var visit func(d *devPiece)
	visit = func(d *devPiece) {
		state[d] = visiting
		for _, lib := range all {
			used := d.usedFrom(lib)
			if len(used) == 0 {
				continue
			}
			switch state[lib] {
			case visiting:
				circle = append(circle, fmt.Sprintf("%s and %s use each other's packages, so %s keeps the published %s.", pieceOf(d.st), pieceOf(lib.st), pieceOf(d.st), strings.Join(used, ", ")))
			case 0:
				visit(lib)
			}
		}
		state[d] = done
		order = append(order, d)
	}
	for _, d := range all {
		if state[d] == 0 {
			visit(d)
		}
	}
	return order, circle
}

// startTogether packs, installs, points the apps at each other and starts
// them. all is in the order of packFirst.
func (a *app) startTogether(ctx context.Context, all []*devPiece, merged map[string]bool) error {
	for i, d := range all {
		if err := installFrom(ctx, d, all[:i], merged); err != nil {
			return err
		}
		var used []string
		for _, app := range all[i+1:] {
			used = append(used, app.usedFrom(d)...)
		}
		if len(used) == 0 {
			continue
		}
		slices.Sort(used)
		if err := packFrom(ctx, d, slices.Compact(used), all); err != nil {
			return err
		}
	}

	// All addresses are known before anything starts.
	unlock, err := shareLock(shareLockWait)
	if err != nil {
		return err
	}
	defer unlock()
	urls := map[string]string{}
	for _, d := range all {
		fileEnv, err := ensurePorts(d.t)
		if err != nil {
			return err
		}
		if url := appAddress(d.t, webPortOf(d.t, fileEnv)); url != "" && d.t.cfg.Dev != "" {
			urls[d.t.repo.Name] = url
		}
	}
	for _, d := range all {
		if err := d.pointAt(urls); err != nil {
			return fmt.Errorf("the address of the other pieces in %s: %w", d.name, err)
		}
	}
	for _, d := range all {
		if err := a.startPiece(ctx, d); err != nil {
			return err
		}
	}
	return nil
}

// packFrom packs the packages used of d.
func packFrom(ctx context.Context, d *devPiece, used []string, all []*devPiece) error {
	var had []config.Pack
	for _, other := range all {
		for _, p := range other.st.Packs {
			if isPackOf(p, d.st) {
				had = append(had, p)
			}
		}
	}
	if d.st.Stale {
		had = nil // built with other packages than before
	}
	packs, err := packPiece(ctx, d.t, d.files, used, packsDir(d.st.Stream), had)
	d.packs = packs
	return err
}

// installFrom installs the packages of libs that d uses, with the ones it keeps
// of pieces that are merged or gone (keptPacks). It puts the published ones back when
// that is none.
func installFrom(ctx context.Context, d *devPiece, libs []*devPiece, merged map[string]bool) error {
	// Also what those libraries need of the others.
	var packs []config.Pack
	for _, lib := range libs {
		direct := d.usedFrom(lib)
		for _, p := range lib.packs {
			p.Direct = slices.Contains(direct, p.Name)
			p.Locked = lockedVersions(d.t, d.files, p.Name)
			packs = append(packs, p)
		}
	}
	packs = append(packs, d.keptPacks(packs, merged)...)

	if slices.ContainsFunc(packs, func(p config.Pack) bool { return p.Direct }) {
		return installInPiece(ctx, d, packs)
	}
	if len(d.st.Packs) == 0 {
		return nil
	}
	return uninstallPacks(ctx, d.t, &d.st)
}

// keptPacks are the packages d has of pieces that are merged, or whose worktree
// is gone, which often is because they were merged, and that now has no others
// for. The version with their change may not be out yet: the published one can
// be older, and still install well. So d keeps them until its own lockfile gets
// another version.
func (d *devPiece) keptPacks(now []config.Pack, merged map[string]bool) []config.Pack {
	done := map[string][]config.Pack{} // by worktree
	for _, p := range d.st.Packs {
		if (merged[config.CanonicalPath(p.Path)] || !config.DirExists(p.Path)) && !slices.ContainsFunc(now, func(n config.Pack) bool { return n.Name == p.Name }) {
			done[p.Path] = append(done[p.Path], p)
		}
	}

	var kept []config.Pack
	for _, path := range config.SortedKeys(done) {
		packs := done[path]
		from := packs[0].Piece + " (" + packs[0].Repo + ") is gone"
		if config.DirExists(path) {
			from = packs[0].Piece + " (" + packs[0].Repo + ") is merged"
		}
		i := slices.IndexFunc(packs, func(p config.Pack) bool {
			return p.Direct && lockedVersions(d.t, d.files, p.Name) != p.Locked
		})
		if i >= 0 {
			fmt.Printf("%s, and the lockfile of %s has another version of %s now, so it gets the published packages.\n", from, pieceOf(d.st), packs[i].Name)
			continue
		}
		fmt.Printf("%s, but %s keeps its packages, as the published ones can be older. It gets those when its lockfile has another version, or with: hagos workstream dev %s --stop\n", from, pieceOf(d.st), d.st.Stream)
		kept = append(kept, packs...)
	}
	return kept
}

// installInPiece installs packs in d, unless it has them.
func installInPiece(ctx context.Context, d *devPiece, packs []config.Pack) error {
	if samePackFiles(d.st.Packs, packs) && !packsReplaced(d.st) {
		d.st.Packs = packs // the commit can be another one with the same content
		return config.SaveStreamDev(d.st)
	}
	return installPacks(ctx, d.t, &d.st, d.files, packs)
}

func samePackFiles(a, b []config.Pack) bool {
	return slices.EqualFunc(a, b, func(x, y config.Pack) bool { return x.Name == y.Name && x.File == y.File })
}

// pieceRefs are the repos whose address the config of t uses.
func pieceRefs(t *target) []string {
	repos := config.PieceURLs(t.cfg.Dev)
	for _, vals := range []map[string]string{t.cfg.Env, t.cfg.Files} {
		for _, v := range vals {
			repos = append(repos, config.PieceURLs(v)...)
		}
	}
	slices.Sort(repos)
	return slices.Compact(repos)
}

// pointAt gives d the addresses in urls that its config uses.
func (d *devPiece) pointAt(urls map[string]string) error {
	mine := map[string]string{}
	for _, repo := range pieceRefs(d.t) {
		if url := urls[repo]; url != "" && repo != d.t.repo.Name {
			mine[repo] = url
		}
	}
	if maps.Equal(mine, d.st.URLs) {
		return config.SaveStreamDev(d.st) // the first time, also when it uses none
	}
	d.st.URLs = mine
	d.st.Changed()
	return saveAndApply(d.t, d.st)
}

// saveAndApply saves st, and writes its addresses in the env file and [files].
func saveAndApply(t *target, st config.StreamDev) error {
	if err := config.SaveStreamDev(st); err != nil {
		return err
	}
	return applyURL(t, config.TemplateVars(t.repo, t.cfg, t.path, t.branch, filepath.Base(t.path))["url"])
}

// startPiece starts the dev server of d, or starts it again when what it runs
// with changed.
func (a *app) startPiece(ctx context.Context, d *devPiece) error {
	t := d.t
	if t.cfg.Dev == "" {
		return d.started()
	}
	wasOpen := t.ws != ""
	port := webPortOf(t, devenv.ReadEnv(filepath.Join(t.path, t.cfg.EnvFile)))

	if port == 0 { // no address to wait for
		if wasOpen && a.hasDevTab(t) {
			if !d.st.Stale {
				return nil
			}
			if _, err := a.replaceDev(t); err != nil {
				return err
			}
			return d.started()
		}
		d.st.Started = true // first, so a failure halfway is undone too
		if err := config.SaveStreamDev(d.st); err != nil {
			return err
		}
		_, err := a.startDev(t, "")
		if !wasOpen {
			d.st.Workspace = t.ws
		}
		if err != nil {
			return errors.Join(err, config.SaveStreamDev(d.st))
		}
		return d.started()
	}

	state, err := appServer(t, "localhost", port)
	if err != nil {
		return err
	}
	if state == serverOn {
		if !stillOld(t, d.st) {
			return d.started()
		}
		if t.ws == "" { // you started it, and Hagos has no tab for it
			if _, err := a.restartIfRuns(t, &d.st); err != nil {
				return err
			}
			return config.SaveStreamDev(d.st)
		}
		if err := a.restartAndWait(ctx, t, "localhost", port); err != nil {
			return err
		}
		if d.st.Started {
			d.st.Servers = serversOf(t)
		}
		return d.started()
	}

	url := config.TemplateVars(t.repo, t.cfg, t.path, t.branch, d.name)["url"]
	started, err := a.startForShare(ctx, t, url, "localhost", port)
	if err != nil {
		return err
	}
	d.st.Started = d.st.Started || started.ours
	d.st.Servers = started.pids
	if !wasOpen {
		d.st.Workspace = t.ws
	}
	if err := d.started(); err != nil {
		started.undo()
		return err
	}
	return nil
}

// started saves that the app of d runs with what it has now.
func (d *devPiece) started() error {
	d.st.Stale, d.st.Old = false, nil
	return config.SaveStreamDev(d.st)
}

// undoTogether puts back the pieces that were new in a run that failed with
// why.
func (a *app) undoTogether(w workstream.Workstream, all []*devPiece, why error) error {
	kept := 0
	for _, d := range all {
		if !d.isNew {
			kept++
		}
	}
	for _, d := range all {
		// The record says what was done to it.
		st, ok := config.LoadStreamDev(d.t.path)
		if !d.isNew || !ok {
			continue
		}
		if err := a.putBack(st); err != nil {
			why = errors.Join(why, err)
		}
	}
	removeOldPacks(w.Name)

	if left := config.StreamDevs(w.Name); len(left) > kept {
		return fmt.Errorf("%w\nNot all is put back. Try again: hagos workstream dev %s --stop", why, w.Name)
	}
	if kept > 0 {
		return fmt.Errorf("%w\nThe pieces that ran together before are not stopped. Run it again when this is fixed, or stop them: hagos workstream dev %s --stop", why, w.Name)
	}
	return fmt.Errorf("%w\nNothing runs together, and all is as before", why)
}

// stopStreamDev puts all pieces of the workstream back. Run again after a
// failure it goes on with the rest.
func (a *app) stopStreamDev(stream string) error {
	var errs []error
	for _, st := range config.StreamDevs(stream) {
		if err := a.putBack(st); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", pieceOf(st), err))
		}
	}
	removeOldPacks(stream)
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("not all pieces of %s are put back:\n%w\nTry again: hagos workstream dev %s --stop", stream, err, stream)
	}
	fmt.Printf("The pieces of %s do not run together any more.\n", stream)
	return nil
}

// endStreamDev is stopStreamDev for a workstream that ends.
func (a *app) endStreamDev(stream string) error {
	if len(config.StreamDevs(stream)) == 0 {
		return nil
	}
	unlock, err := streamDevLock(streamDevWait)
	if err != nil {
		return fmt.Errorf("the pieces of %s still run together: %w: hagos workstream dev %s --stop", stream, err, stream)
	}
	defer unlock()
	if len(config.StreamDevs(stream)) == 0 {
		return nil
	}
	return a.stopStreamDev(stream)
}

// putBack takes the piece of st out of the run: its dev server stops when we
// started it, and else starts again with its usual addresses and packages.
// The record goes last, so a failure can be tried again.
func (a *app) putBack(st config.StreamDev) error {
	if !config.DirExists(st.Path) {
		return config.ForgetStreamDev(st.Path)
	}
	t, err := a.pieceTarget(st.Path)
	if err != nil {
		return err
	}

	stopped := false
	var restart bool
	if err := withShareLock(shareLockWait, func() error {
		if _, shared := config.LoadShare(t.path); st.Started && shared {
			fmt.Printf("%s is shared, so its dev server goes on. hagos unshare %s ends the share.\n", filepath.Base(t.path), filepath.Base(t.path))
		} else if st.Started {
			if stopped = a.stopDev(t, st.Servers); stopped {
				fmt.Printf("Stopped the dev server of %s\n", pieceOf(st))
			}
			// One that survived its tab, or one you started: Hagos cannot tell.
			if left := serversOf(t); len(left) > 0 && len(st.Servers) == 0 {
				fmt.Printf("A server still runs in %s. If you did not start it, stop it with: kill %s\n", pieceOf(st), pidList(left))
			}
			a.closeOpened(t, st.Workspace)
		}
		restart = !stopped && (st.Stale || len(st.URLs) > 0 || len(st.Packs) > 0)
		if len(st.URLs) == 0 {
			return nil
		}
		st.URLs = nil
		st.Changed()
		return saveAndApply(t, st)
	}); err != nil {
		return err
	}

	// Without the lock: an install can take long, and hagos share waits for it.
	if len(st.Packs) > 0 || len(st.Roots) > 0 {
		if err := uninstallPacks(context.Background(), t, &st); err != nil {
			return err
		}
	}
	if restart {
		if err := withShareLock(shareLockWait, func() error {
			_, err := a.restartIfRuns(t, &st)
			return err
		}); err != nil {
			return err
		}
	}
	return config.ForgetStreamDev(t.path)
}

// withShareLock runs do while no share starts or stops the same dev server.
func withShareLock(wait time.Duration, do func() error) error {
	unlock, err := shareLock(wait)
	if err != nil {
		return err
	}
	defer unlock()
	return do()
}

// closeOpened closes workspace ws that we opened for the dev server of t,
// unless someone uses it now.
func (a *app) closeOpened(t *target, ws string) {
	if ws == "" || ws != t.ws {
		return
	}
	tabs, err := a.h.Tabs(ws)
	agents, aerr := a.h.Agents()
	for _, ag := range agents {
		if ag.WorkspaceID == ws {
			return
		}
	}
	if err == nil && aerr == nil && len(tabs) <= 1 && a.h.WorkspaceClose(ws) == nil {
		t.ws = ""
	}
}

// restartIfRuns restarts the dev server of t, the piece of st, when one runs,
// and keeps in st (not saved) how that went. It does not wait for it to
// answer.
func (a *app) restartIfRuns(t *target, st *config.StreamDev) (restarted bool, err error) {
	running := serversOf(t)
	if len(running) == 0 && (t.ws == "" || !a.hasDevTab(t)) {
		st.Stale = false // nothing has the old
		return false, nil
	}
	if _, restarted, err = a.restartDev(t); err != nil {
		return false, err
	}
	if !restarted {
		st.Stale, st.Old = true, running
		return false, nil
	}
	st.Stale, st.Old, st.Servers = false, nil, nil
	return true, nil
}

// stillOld tells whether the app of st runs with what it had before.
func stillOld(t *target, st config.StreamDev) bool {
	if !st.Stale || len(st.Old) == 0 {
		return st.Stale
	}
	return slices.ContainsFunc(serversOf(t), func(pid int) bool { return slices.Contains(st.Old, pid) })
}

// keepPieceServer leaves the dev server in the worktree at path to you, as
// keepServer does: you ran hagos dev.
func keepPieceServer(path string) error {
	if st, ok := config.LoadStreamDev(path); !ok || !st.Started {
		return nil
	}
	unlock, err := streamDevLock(streamDevWait)
	if err != nil {
		return err
	}
	defer unlock()

	st, ok := config.LoadStreamDev(path)
	if !ok || !st.Started {
		return nil // stopped meanwhile
	}
	st.Started, st.Workspace, st.Servers = false, "", nil
	return config.SaveStreamDev(st)
}

// pieceRemoved is for after the worktree at path was removed: the pieces that
// used its address get the usual one again. They keep its packages: it often
// goes because it was merged, and the new version may not be out yet. It says
// so, and tells you when nobody reads the output (auto gc).
func (a *app) pieceRemoved(path string) error {
	gone, ok := config.LoadStreamDev(path)
	if !ok {
		return nil
	}
	err := a.dropRemoved(gone)
	if err != nil && !interactive() {
		workstreamNotify("Pieces of "+gone.Stream, oneLine(err.Error()), filepath.Base(path))
	}
	return err
}

func (a *app) dropRemoved(gone config.StreamDev) error {
	unlock, err := streamDevLock(pieceRemovedWait)
	if err != nil {
		return fmt.Errorf("another hagos workstream dev still runs, so pieces of %s can still use %s, which is gone. Put it right after with: hagos workstream dev %s", gone.Stream, pieceOf(gone), gone.Stream)
	}
	defer unlock()

	gone, ok := config.LoadStreamDev(gone.Path)
	if !ok {
		return nil // stopped meanwhile
	}
	return a.dropGone(gone)
}

// dropGone forgets the piece gone, and takes its address from the others.
func (a *app) dropGone(gone config.StreamDev) error {
	name := pieceOf(gone)
	var errs []error
	for _, st := range config.StreamDevs(gone.Stream) {
		if config.SamePath(st.Path, gone.Path) || !config.DirExists(st.Path) {
			continue
		}
		var said []string
		if st.URLs[gone.Repo] != "" {
			if err := withShareLock(pieceRemovedWait, func() error { return a.withoutAddress(st, gone.Repo) }); err != nil {
				errs = append(errs, fmt.Errorf("%s still uses %s, which is gone: %w", pieceOf(st), name, err))
				continue
			}
			said = append(said, fmt.Sprintf("uses the usual address of %s again", gone.Repo))
		}
		if slices.ContainsFunc(st.Packs, func(p config.Pack) bool { return isPackOf(p, gone) }) {
			said = append(said, "keeps its packages until it gets another version of them, or until: hagos workstream dev "+gone.Stream+" --stop")
		}
		if len(said) == 0 {
			continue
		}

		text := fmt.Sprintf("%s is gone. %s %s", name, pieceOf(st), strings.Join(said, ", and "))
		fmt.Println(text)
		if !interactive() {
			workstreamNotify("Pieces of "+gone.Stream, text, filepath.Base(st.Path))
		}
	}
	if len(errs) > 0 { // the record stays, so --stop finds all
		return fmt.Errorf("%w\nPut it right with: hagos workstream dev %s (--stop puts all back)", errors.Join(errs...), gone.Stream)
	}
	err := config.ForgetStreamDev(gone.Path)
	removeOldPacks(gone.Stream)
	return err
}

// isPackOf tells whether p was packed in the piece of st.
func isPackOf(p config.Pack, st config.StreamDev) bool {
	return config.SamePath(p.Path, st.Path)
}

// withoutAddress gives the piece of st the usual address of repo.
func (a *app) withoutAddress(st config.StreamDev, repo string) error {
	t, err := a.pieceTarget(st.Path)
	if err != nil {
		return err
	}
	st.URLs = maps.Clone(st.URLs)
	delete(st.URLs, repo)
	st.Changed()
	if err := saveAndApply(t, st); err != nil {
		return err
	}

	restarted, err := a.restartIfRuns(t, &st)
	if err != nil {
		return err
	}
	if err := config.SaveStreamDev(st); err != nil {
		return err
	}

	// Which processes those are, so --stop finds them when they survive their
	// tab. One that does not come up is no reason to stop here: hagos
	// workstream show says it. It waits no longer than for the locks.
	ctx, cancel := context.WithTimeout(context.Background(), pieceRemovedWait)
	defer cancel()
	port := webPortOf(t, devenv.ReadEnv(filepath.Join(t.path, t.cfg.EnvFile)))
	if !restarted || !st.Started || port == 0 || waitForApp(ctx, t, "localhost", port) != nil {
		return nil
	}
	st.Servers = serversOf(t)
	return config.SaveStreamDev(st)
}

// --- what is shown ---

// togetherView is a piece that runs together with others, in hagos workstream
// show.
type togetherView struct {
	Piece string            `json:"piece"`
	Repo  string            `json:"repo"`
	URL   string            `json:"url,omitempty"`  // where its app is
	URLs  map[string]string `json:"urls,omitempty"` // the addresses of others it got, by repo
	Packs []config.Pack     `json:"packs,omitempty"`
	Notes []string          `json:"notes,omitempty"` // what is not right any more
}

// together are the pieces of the workstream that run together now.
func (a *app) together(stream string) []togetherView {
	var out []togetherView
	for _, st := range config.StreamDevs(stream) {
		v := togetherView{Piece: filepath.Base(st.Path), Repo: st.Repo, URLs: st.URLs}
		for _, p := range st.Packs {
			if p.Direct {
				v.Packs = append(v.Packs, p)
			}
		}
		r, err := git.Find(st.Path)
		if err != nil {
			v.Notes = append(v.Notes, "its worktree is gone")
			out = append(out, v)
			continue
		}
		cfg, err := config.Load(r)
		if err != nil {
			v.Notes = append(v.Notes, "its config does not load: "+oneLine(err.Error()))
			out = append(out, v)
			continue
		}

		t := &target{repo: r, cfg: cfg, path: r.Checkout, branch: r.Branch}
		if cfg.Dev != "" {
			port := webPortOf(t, devenv.ReadEnv(filepath.Join(t.path, cfg.EnvFile)))
			v.URL = appAddress(t, port)
			switch {
			case port > 0 && !devenv.PortAnswers(port):
				v.Notes = append(v.Notes, "its dev server does not answer")
			case stillOld(t, st):
				v.Notes = append(v.Notes, "its dev server did not start again since the last change")
			}
		}
		if packsReplaced(st) {
			v.Notes = append(v.Notes, "an install there put the published packages back")
		}
		v.Notes = append(v.Notes, oldPacks(stream, st)...)
		out = append(out, v)
	}

	// An address changes when its piece is shared, or not any more.
	for i, v := range out {
		for _, other := range out {
			if had := v.URLs[other.Repo]; had != "" && other.URL != "" && had != other.URL {
				out[i].Notes = append(out[i].Notes, fmt.Sprintf("%s is at %s now", other.Repo, other.URL))
			}
		}
	}
	return out
}

// oldPacks says which packages in the piece of st are from another commit than
// their library is at now.
func oldPacks(stream string, st config.StreamDev) []string {
	var notes []string
	for _, lib := range config.StreamDevs(stream) {
		i := slices.IndexFunc(st.Packs, func(p config.Pack) bool { return isPackOf(p, lib) })
		if i < 0 || !config.DirExists(lib.Path) {
			continue
		}
		now, err := git.RunCtx(lib.Path, "rev-parse", "--short", "HEAD")
		if err == nil && now != st.Packs[i].Commit {
			notes = append(notes, fmt.Sprintf("%s is at %s now", filepath.Base(lib.Path), now))
		}
	}
	return notes
}

// has says what the piece got of the others: "api at https://..., @acme/ui
// from ui-invites (ui) at 1a2b3c4".
func (v togetherView) has() string {
	var parts []string
	for _, repo := range config.SortedKeys(v.URLs) {
		parts = append(parts, repo+" at "+v.URLs[repo])
	}

	names := map[string][]string{} // by where they are from
	var from []string
	for _, p := range v.Packs {
		where := p.Piece + " (" + p.Repo + ") at " + p.Commit
		if p.Dirty {
			where += " and changes that are not committed"
		}
		if !config.DirExists(p.Path) {
			where += " (the piece is gone)"
		}
		if names[where] == nil {
			from = append(from, where)
		}
		names[where] = append(names[where], p.Name)
	}
	for _, where := range from {
		parts = append(parts, strings.Join(names[where], " + ")+" from "+where)
	}
	return strings.Join(parts, ", ")
}

// printTogether says where the apps are, and which of the others each has.
// The ones that others have come last.
func (a *app) printTogether(w workstream.Workstream, all []*devPiece) {
	views := a.together(w.Name)
	used := map[string]bool{}
	linked := false
	for _, v := range views {
		for repo := range v.URLs {
			used[repo] = true
		}
		for _, p := range v.Packs {
			used[p.Repo] = true
		}
		linked = linked || v.has() != ""
	}
	slices.SortStableFunc(views, func(x, y togetherView) int {
		if used[x.Repo] == used[y.Repo] {
			return 0
		}
		if used[y.Repo] {
			return -1
		}
		return 1
	})

	fmt.Printf("\nThe pieces of %s run together:\n", w.Name)
	for _, v := range views {
		i := slices.IndexFunc(all, func(d *devPiece) bool { return d.name == v.Piece && d.t.repo.Name == v.Repo })
		where := v.URL
		switch {
		case where != "":
		case i >= 0 && all[i].t.cfg.Dev == "":
			where = "no dev command, so nothing was started"
		default:
			where = "no web_port in its config, so it has no address here"
		}
		fmt.Printf("  %s (%s)  %s\n", v.Piece, v.Repo, where)
		if has := v.has(); has != "" {
			fmt.Printf("    uses %s\n", has)
		}
		for _, note := range v.Notes {
			fmt.Printf("    ! %s\n", note)
		}
	}
	if !linked && len(views) > 1 {
		fmt.Println("None of them uses another one: no config has {ws.<repo>.url:...}, and no package.json has a package of another piece.")
	}
	fmt.Printf("After a change in a library, run it again. Stop with: hagos workstream dev %s --stop\n", w.Name)
}

// printDev is the part of hagos workstream show about the pieces that run
// together.
func printDev(w workstream.Workstream, views []togetherView) {
	if len(views) == 0 {
		return
	}
	fmt.Println("\nThese run together:")
	old := false
	for _, v := range views {
		fmt.Printf("  %s (%s)  %s\n", v.Piece, v.Repo, config.OrDash(v.URL))
		if has := v.has(); has != "" {
			fmt.Printf("    uses %s\n", has)
		}
		for _, note := range v.Notes {
			fmt.Printf("    ! %s\n", note)
			old = true
		}
	}
	if old {
		fmt.Printf("Bring it up to date with: hagos workstream dev %s\n", w.Name)
	}
}
