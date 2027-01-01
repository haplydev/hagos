package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/manifest"
)

// An app gets the library of another piece (hagos workstream dev) as it would
// be published: packed with pnpm pack, and installed from that file. A link to
// the library's folder would give the app two Reacts.
//
// Nothing of it is in a file git follows. pnpm gets the file from a hook
// (packHook), not from package.json, and the lockfile it writes is put back
// right after.

const (
	packBuildWait   = 15 * time.Minute
	packInstallWait = 10 * time.Minute

	pnpmLock = "pnpm-lock.yaml"
)

// noDepsCheck keeps pnpm run, from version 11, from installing first: the
// lockfile has the published package, so that would put it back.
const noDepsCheck = "pnpm_config_verify_deps_before_run"

// packageFiles are the package.json files of the worktree at path, as they are
// there now.
func packageFiles(ctx context.Context, path string) ([]manifest.Manifest, error) {
	files, _, err := manifest.Read(ctx, git.Output, path, "")
	return files, err
}

// directUses are the packages of names that files use themselves, and have
// from a registry: not one that is a package of the same repo.
func directUses(files []manifest.Manifest, names []string) []string {
	_, uses := packagesIn(files)
	return slices.DeleteFunc(slices.Clone(names), func(name string) bool { return !uses[name] })
}

// packOrder is names with the packages of the same repo they need, each after
// the ones it needs itself. dirs says where each is, a slash path.
func packOrder(files []manifest.Manifest, names []string) (order []string, dirs map[string]string) {
	byName := map[string]manifest.Manifest{}
	dirs = map[string]string{}
	for _, m := range files {
		if _, ok := byName[m.Name]; m.Name != "" && !ok {
			byName[m.Name], dirs[m.Name] = m, path.Dir(m.File)
		}
	}

	seen := map[string]bool{}
	var add func(name string)
	add = func(name string) {
		m, ok := byName[name]
		if !ok || seen[name] {
			return
		}
		seen[name] = true
		for _, deps := range []map[string]string{m.Dependencies, m.OptionalDependencies} {
			for _, dep := range config.SortedKeys(deps) {
				add(dep)
			}
		}
		order = append(order, name)
	}
	for _, name := range names {
		add(name)
	}
	return order, dirs
}

// packCommandError is a command that failed, with all it printed.
type packCommandError struct {
	error
	out string
}

// lockfileIsOld tells whether pnpm refused --frozen-lockfile, as package.json
// or the settings have a change the lockfile does not have. Nothing else that
// fails, like the network, has these codes.
func lockfileIsOld(err error) bool {
	failed, ok := errors.AsType[packCommandError](err)
	return ok && (strings.Contains(failed.out, "ERR_PNPM_OUTDATED_LOCKFILE") || strings.Contains(failed.out, "ERR_PNPM_LOCKFILE_CONFIG_MISMATCH"))
}

// runPackCommand runs a command in folder dir of the worktree of t. It prints
// the command, and its last lines when it fails. A variable for tests.
var runPackCommand = func(ctx context.Context, t *target, dir string, args ...string) error {
	env, _ := worktreeEnv(t.repo, t.cfg, t.path)
	if t.cfg.Mise {
		toolsFirstInPath(env, reusedToolPaths(t.path, os.Environ(), os.Stdout))
	}
	if st, ok := config.LoadStreamDev(t.path); ok && len(st.Packs) > 0 {
		env[noDepsCheck] = "false"
	}

	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	if p := env["PATH"]; p != "" { // exec looks in the PATH of this process
		for _, d := range filepath.SplitList(p) {
			if f := filepath.Join(d, args[0]); isExec(f) {
				cmd = exec.CommandContext(ctx, f, args[1:]...)
				break
			}
		}
	}
	cmd.Dir, cmd.Env = filepath.Join(t.path, filepath.FromSlash(dir)), os.Environ()
	for _, k := range config.SortedKeys(env) {
		cmd.Env = append(cmd.Env, k+"="+env[k])
	}
	// What it starts goes with it, also when you stop this.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second

	out, err := cmd.CombinedOutput()
	if err == nil {
		return nil
	}
	if cause := context.Cause(ctx); errors.Is(cause, context.DeadlineExceeded) {
		err = errors.New("it took too long")
	} else if cause != nil {
		err = errors.New("stopped")
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	for _, line := range lines[max(len(lines)-15, 0):] {
		fmt.Println("  " + termSafe(line))
	}
	return packCommandError{fmt.Errorf("%s in %s: %w", strings.Join(args, " "), config.Tilde(cmd.Dir), err), string(out)}
}

// buildPackages builds the packages names of t: with the repo's build
// setting, or else the build script of each. pnpm pack runs prepack itself.
func buildPackages(ctx context.Context, t *target, names []string, dirs map[string]string) error {
	ctx, cancel := context.WithTimeout(ctx, packBuildWait)
	defer cancel()

	if t.cfg.Build != "" {
		command := config.Expand(t.cfg.Build, config.TemplateVars(t.repo, t.cfg, t.path, t.branch, filepath.Base(t.path)))
		fmt.Printf("$ %s   # in %s\n", command, filepath.Base(t.path))
		return runPackCommand(ctx, t, ".", "sh", "-c", command)
	}
	for _, name := range names {
		var file struct {
			Scripts map[string]any `json:"scripts"`
		}
		data, err := git.ReadIn(t.path, filepath.FromSlash(path.Join(dirs[name], "package.json")))
		if err != nil {
			return err
		}
		_ = json.Unmarshal(data, &file) // it was read once already
		switch {
		case file.Scripts["prepack"] != nil:
		case file.Scripts["build"] != nil:
			fmt.Printf("$ pnpm run build   # %s in %s\n", name, filepath.Base(t.path))
			if err := runPackCommand(ctx, t, dirs[name], "pnpm", "run", "build"); err != nil {
				return err
			}
		default:
			fmt.Printf("%s has no build or prepack script, so it is packed as it is. If it needs a build, set build = \"...\" in the config of %s.\n", name, t.repo.Name)
		}
	}
	return nil
}

// packPiece builds the packages of t that others use, with the ones of the
// same repo they need, and packs them in dir. had are the packs from before:
// they are still good at the same commit, when nothing else changed.
func packPiece(ctx context.Context, t *target, files []manifest.Manifest, names []string, dir string, had []config.Pack) ([]config.Pack, error) {
	commit, err := git.RunCtx(t.path, "rev-parse", "--short", "HEAD")
	if err != nil {
		return nil, err
	}
	dirty := len(changedFiles(t)) > 0
	order, dirs := packOrder(files, names)
	if same := samePacks(had, order, commit); same != nil && !dirty {
		return same, nil
	}

	if err := buildPackages(ctx, t, order, dirs); err != nil {
		return nil, fmt.Errorf("could not build the packages of %s: %w", filepath.Base(t.path), err)
	}
	ctx, cancel := context.WithTimeout(ctx, packInstallWait)
	defer cancel()
	var packs []config.Pack
	for _, name := range order {
		file, err := packOne(ctx, t, name, dirs[name], dir)
		if err != nil {
			return nil, fmt.Errorf("could not pack %s: %w", name, err)
		}
		packs = append(packs, config.Pack{Name: name, File: file, Path: t.path, Piece: filepath.Base(t.path), Repo: t.repo.Name, Commit: commit, Dirty: dirty})
	}
	return packs, nil
}

// samePacks are the packs of had for names, or nil when one is missing, or is
// not of commit as it is.
func samePacks(had []config.Pack, names []string, commit string) []config.Pack {
	var same []config.Pack
	for _, name := range names {
		i := slices.IndexFunc(had, func(p config.Pack) bool {
			_, err := os.Stat(p.File)
			return p.Name == name && p.Commit == commit && !p.Dirty && err == nil
		})
		if i < 0 {
			return nil
		}
		p := had[i]
		p.Direct = false // that is for each app
		same = append(same, p)
	}
	return same
}

// packOne packs the package in folder from of t, and gives the file. Its name
// has a hash of what is in it: pnpm, Next and others take a file they have
// seen for the same package.
func packOne(ctx context.Context, t *target, name, from, dir string) (string, error) {
	tmp, err := os.MkdirTemp(dir, ".pack-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)

	if err := runPackCommand(ctx, t, from, "pnpm", "pack", "--pack-destination", tmp); err != nil {
		return "", err
	}
	made, _ := filepath.Glob(filepath.Join(tmp, "*.tgz"))
	if len(made) != 1 {
		return "", fmt.Errorf("pnpm pack made %s", config.Plural(len(made), "file"))
	}
	data, err := os.ReadFile(made[0])
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	file := filepath.Join(dir, config.Slugify(name, 60)+"-"+hex.EncodeToString(sum[:6])+".tgz")
	return file, os.Rename(made[0], file)
}

// packHook is the pnpm hook that installs packs for the packages with their
// names, wherever they are used: also by another package. The app's own
// packages (workspace:) stay.
func packHook(packs []config.Pack) ([]byte, error) {
	files := map[string]string{}
	for _, p := range packs {
		files[p.Name] = "file:" + p.File
	}
	data, err := json.Marshal(files)
	if err != nil {
		return nil, err
	}
	return []byte(`// Made by Hagos for hagos workstream dev.
const packs = ` + string(data) + `

function readPackage(pkg) {
  for (const deps of [pkg.dependencies, pkg.devDependencies, pkg.optionalDependencies]) {
    for (const name of Object.keys(deps ?? {})) {
      if (Object.hasOwn(packs, name) && !String(deps[name]).startsWith('workspace:')) deps[name] = packs[name]
    }
  }
  return pkg
}

module.exports = { hooks: { readPackage } }
`), nil
}

// installRoots finds where in t the packages names are installed: the folders
// with a pnpm lockfile, and the places in node_modules, as paths in the
// worktree.
func installRoots(t *target, files []manifest.Manifest, names []string) (roots, links []string, err error) {
	for _, m := range files {
		var used []string
		for _, name := range names {
			if m.Dependencies[name] != "" || m.DevDependencies[name] != "" || m.OptionalDependencies[name] != "" {
				used = append(used, name)
			}
		}
		if len(used) == 0 {
			continue
		}

		dir := path.Dir(m.File)
		root := dir
		for !fileIn(t.path, path.Join(root, pnpmLock)) {
			if root == "." {
				return nil, nil, fmt.Errorf("%s uses %s in %s, but has no %s: only pnpm can install the package of another piece", filepath.Base(t.path), strings.Join(used, ", "), m.File, pnpmLock)
			}
			root = path.Dir(root)
		}
		roots = append(roots, root)
		for _, name := range used {
			links = append(links, path.Join(dir, "node_modules", name))
		}
	}
	slices.Sort(roots)
	return slices.Compact(roots), links, nil
}

func fileIn(dir, name string) bool {
	info, err := os.Stat(filepath.Join(dir, filepath.FromSlash(name)))
	return err == nil && info.Mode().IsRegular()
}

// pnpmInstall are the flags all installs here have. A build script nobody
// approved, and a package from a file that another package needs, are an error
// in new versions. pnpm 9 and 10 take them too.
var pnpmInstall = []string{"pnpm", "install", "--config.strict-dep-builds=false", "--config.block-exotic-subdeps=false"}

// lockedVersions are the versions of the package name in the lockfiles of t,
// like "1.0.0".
func lockedVersions(t *target, files []manifest.Manifest, name string) string {
	key := regexp.MustCompile(`(?m)^  ['"]?/?` + regexp.QuoteMeta(name) + `@([^'"():\s]+)`)
	found := map[string]bool{}
	for _, m := range files { // a lockfile is next to a package.json
		lock, err := git.ReadIn(t.path, filepath.FromSlash(path.Join(path.Dir(m.File), pnpmLock)))
		if err != nil {
			continue
		}
		for _, match := range key.FindAllSubmatch(lock, -1) {
			found[string(match[1])] = true
		}
	}
	return strings.Join(config.SortedKeys(found), ", ")
}

// installPacks installs packs in the app of st, and keeps in st what it did.
// The lockfile is as before when it is done, also when it fails.
func installPacks(ctx context.Context, t *target, st *config.StreamDev, files []manifest.Manifest, packs []config.Pack) error {
	ctx, cancel := context.WithTimeout(ctx, packInstallWait)
	defer cancel()

	var direct []string
	for _, p := range packs {
		if p.Direct {
			direct = append(direct, p.Name)
		}
	}
	roots, links, err := installRoots(t, files, direct)
	if err != nil {
		return err
	}
	hook, err := packHook(packs)
	if err != nil {
		return err
	}
	dir := packsDir(st.Stream)
	hookFile := filepath.Join(dir, "hook-"+config.Slugify(filepath.Base(t.path), 40)+".cjs")
	if err := config.WriteFileAtomic(hookFile, hook, 0o600); err != nil {
		return err
	}
	defer os.Remove(hookFile)

	// Before the install: what is half done is undone from the record.
	st.Packs, st.Links = packs, nil
	st.Changed()
	st.Roots = slices.Compact(slices.Sorted(slices.Values(append(slices.Clone(st.Roots), roots...))))
	if err := config.SaveStreamDev(*st); err != nil {
		return err
	}
	fmt.Printf("Installing %s in %s\n", strings.Join(direct, ", "), filepath.Base(t.path))
	for _, root := range roots {
		if err := installKeepingLock(ctx, t, dir, root, hookFile); err != nil {
			return err
		}
	}
	clearViteCache(t, links)

	st.Links = map[string]string{}
	for _, link := range links {
		if to, err := filepath.EvalSymlinks(filepath.Join(t.path, filepath.FromSlash(link))); err == nil {
			st.Links[link] = to
		}
	}
	return config.SaveStreamDev(*st)
}

// installKeepingLock runs pnpm install with the hook in root, and puts the
// lockfile back. Without a lockfile pnpm 12 moves other packages to newer
// versions, so it must have it.
func installKeepingLock(ctx context.Context, t *target, dir, root, hookFile string) error {
	lock := filepath.FromSlash(path.Join(root, pnpmLock))
	if err := putLockBack(t, dir, root); err != nil { // of a run that was killed
		return err
	}
	before, err := git.ReadIn(t.path, lock)
	if err != nil {
		return err
	}
	kept := keptLock(t, dir, root)
	if err := config.WriteFileAtomic(kept, before, 0o600); err != nil {
		return err
	}

	wanted, err := packageFiles(ctx, t.path)
	if err != nil {
		return err
	}

	args := append(slices.Clone(pnpmInstall), "--no-frozen-lockfile", "--config.global-pnpmfile="+hookFile)
	err = runPackCommand(ctx, t, root, args...)
	where := filepath.Join(config.Tilde(t.path), lock)
	now, rerr := git.ReadIn(t.path, lock)
	switch {
	case rerr == nil && bytes.Equal(now, before):
	case rerr != nil || hasPackedFile(now):
		if werr := git.WriteIn(t.path, lock, before, 0o644); werr != nil {
			return errors.Join(err, fmt.Errorf("could not put %s back (a copy is in %s): %w", where, kept, werr))
		}
	default: // the agent there ran an install at the same time
		err = errors.Join(err, fmt.Errorf("%s was changed by someone else during the install, so it is left as it is; try again", where))
	}

	// What pnpm add did at the same time can be lost in the lockfile, but not
	// in package.json. An install without the hook adds it again.
	if is, ferr := packageFiles(ctx, t.path); ferr == nil && !reflect.DeepEqual(wanted, is) {
		changed := fmt.Errorf("a package.json in %s was changed by someone else during the install; try again when that work is done", filepath.Base(t.path))
		if serr := runPackCommand(ctx, t, root, append(slices.Clone(pnpmInstall), "--no-frozen-lockfile")...); serr != nil {
			changed = fmt.Errorf("%w. %s can lack that change, so run pnpm install there first: %w", changed, where, serr)
		}
		err = errors.Join(err, changed)
	}
	return errors.Join(err, os.Remove(kept))
}

// hasPackedFile tells whether a lockfile has one of our packed files in it.
func hasPackedFile(lock []byte) bool {
	return bytes.Contains(lock, []byte("/"+filepath.Base(config.StreamDevDir())+"/"))
}

// keptLock is the copy of a lockfile while pnpm writes another one there.
func keptLock(t *target, dir, root string) string {
	sum := sha256.Sum256([]byte(config.CanonicalPath(t.path) + "\x00" + root))
	return filepath.Join(dir, "lock-"+hex.EncodeToString(sum[:8]))
}

// putLockBack puts back the lockfile a killed run left. Only when it is the
// one of that run, with our packed files in it: someone may have changed it
// since.
func putLockBack(t *target, dir, root string) error {
	kept := keptLock(t, dir, root)
	before, err := os.ReadFile(kept)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	lock := filepath.FromSlash(path.Join(root, pnpmLock))
	now, err := git.ReadIn(t.path, lock)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if err != nil || hasPackedFile(now) {
		if err := git.WriteIn(t.path, lock, before, 0o644); err != nil {
			return err
		}
	}
	return os.Remove(kept)
}

// uninstallPacks puts the published packages back in the app of st.
func uninstallPacks(ctx context.Context, t *target, st *config.StreamDev) error {
	ctx, cancel := context.WithTimeout(ctx, packInstallWait)
	defer cancel()

	name := filepath.Base(t.path)
	st.Changed()
	if err := config.SaveStreamDev(*st); err != nil {
		return err
	}
	if len(st.Roots) > 0 {
		fmt.Printf("Installing the published packages in %s again\n", name)
	}
	for _, root := range st.Roots {
		if err := putLockBack(t, packsDir(st.Stream), root); err != nil {
			return err
		}
		if !fileIn(t.path, path.Join(root, pnpmLock)) {
			continue // the branch has no such project any more
		}
		err := runPackCommand(ctx, t, root, append(slices.Clone(pnpmInstall), "--frozen-lockfile")...)
		if lockfileIsOld(err) {
			fmt.Printf("%s in %s does not have all of package.json, so this install updates it\n", path.Join(root, pnpmLock), name)
			err = runPackCommand(ctx, t, root, append(slices.Clone(pnpmInstall), "--no-frozen-lockfile")...)
		}
		if err != nil {
			return fmt.Errorf("%s still has the packages of other pieces: %w", name, err)
		}
	}
	clearViteCache(t, slices.Collect(maps.Keys(st.Links)))

	st.Packs, st.Roots, st.Links = nil, nil, nil
	return config.SaveStreamDev(*st)
}

// clearViteCache removes what Vite made of the packages before. Vite 5 looks
// at the lockfile to see if they changed, and that is as it was.
func clearViteCache(t *target, links []string) {
	_ = git.InRoot(t.path, func(root *os.Root) error {
		for _, link := range links {
			dir, _, _ := strings.Cut(link, "node_modules/")
			_ = root.RemoveAll(filepath.FromSlash(path.Join(dir, "node_modules", ".vite")))
		}
		return nil
	})
}

// packsReplaced tells whether an install since put other packages in the
// place of the packed ones.
func packsReplaced(st config.StreamDev) bool {
	for link, was := range st.Links {
		if now, err := filepath.EvalSymlinks(filepath.Join(st.Path, filepath.FromSlash(link))); err != nil || now != was {
			return true
		}
	}
	return len(st.Packs) > 0 && len(st.Links) == 0 // the install did not finish
}

// packsDir has the packed files of a workstream.
func packsDir(stream string) string { return filepath.Join(config.StreamDevDir(), stream) }

// removeOldPacks deletes the packed files no piece uses any more.
func removeOldPacks(stream string) {
	used := map[string]bool{}
	sts := config.StreamDevs(stream)
	if len(sts) == 0 {
		_ = os.RemoveAll(packsDir(stream))
		return
	}
	for _, st := range sts {
		for _, p := range st.Packs {
			used[p.File] = true
		}
	}
	files, _ := filepath.Glob(filepath.Join(packsDir(stream), "*.tgz"))
	for _, f := range files {
		if !used[f] {
			_ = os.Remove(f)
		}
	}
}
