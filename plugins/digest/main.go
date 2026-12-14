// Command hagos-digest is the hagos plugin that sends you a morning
// summary of what changed in your repos. At the times in its config it
// fetches each repo, reads the new commits on origin's default branch,
// asks Claude to sum them up, saves a page with the pictures and videos from
// the merged PRs, and notifies you. It talks to Hagos as
// docs/plugins-plan.md says, and does not import Hagos.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"text/tabwriter"
	"time"
	"unsafe"
)

const usage = `hagos-digest: the hagos plugin that sends you a morning summary of what changed in your repos

  hagos-digest [show] [id]   the last digest, or one by its id, and when the next comes (-o json)
  hagos-digest list          the saved digests, newest first (-o json)
  hagos-digest send          make and send one now (--dry-run: only print it)
  hagos-digest open          the last digest's page, with the pictures from the PRs
  hagos-digest doctor        check the config, claude and gh
  hagos-digest watch         send the digest when it is due (the watch service runs it)
  hagos-digest describe      what this plugin can do

Run them as hagos digest <command> (or hagos plugin digest <command>).
Turn it on in ~/.config/hagos/config.toml:

  [plugins.digest]
  at = ["07:00"]        # times of day; default 07:00
  days = ["mon", "fri"] # the days it is sent; default every day
  repos = ["myapp"]     # only these repos; default the ones you commit to
  model = "sonnet"      # the Claude model that writes it; default sonnet
`

// config is [plugins.digest], which Hagos gives as JSON.
type config struct {
	At    []string `json:"at"`
	Days  []string `json:"days"`
	Repos []string `json:"repos"`
	Model string   `json:"model"`
}

var weekdays = []string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"}

func loadConfig() (config, error) {
	var c config
	if s := os.Getenv("HAGOS_PLUGIN_CONFIG"); s != "" {
		if err := json.Unmarshal([]byte(s), &c); err != nil {
			return c, fmt.Errorf("the [plugins.digest] config: %w", err)
		}
	}
	if len(c.At) == 0 {
		c.At = []string{"07:00"}
	}
	for _, at := range c.At {
		if _, err := time.Parse("15:04", at); err != nil {
			return c, fmt.Errorf("plugins.digest.at: %q is not a time of day like 09:00", at)
		}
	}
	for _, day := range c.Days {
		if !slices.Contains(weekdays, day) {
			return c, fmt.Errorf("plugins.digest.days: %q is not one of %s", day, strings.Join(weekdays, ", "))
		}
	}
	c.Model = strings.TrimSpace(c.Model)
	if c.Model == "" {
		c.Model = "sonnet"
	}
	if strings.HasPrefix(c.Model, "-") || strings.ContainsAny(c.Model, " \t\n") {
		return c, fmt.Errorf("plugins.digest.model: %q is no model name (like sonnet)", c.Model)
	}
	return c, nil
}

// nextAt is the first time after from that the digest is due, or zero.
func (c config) nextAt(from time.Time) time.Time {
	var best time.Time
	for _, at := range c.At {
		t, err := time.Parse("15:04", at)
		if err != nil {
			continue
		}
		for day := 0; day <= 7; day++ { // 7: the same day next week, when today's time has passed
			next := time.Date(from.Year(), from.Month(), from.Day()+day, t.Hour(), t.Minute(), 0, 0, from.Location())
			if len(c.Days) > 0 && !slices.Contains(c.Days, weekdays[next.Weekday()]) {
				continue
			}
			if next.After(from) && (best.IsZero() || next.Before(best)) {
				best = next
			}
		}
	}
	return best
}

// on says if the config turns the plugin on. Hagos tells it in
// HAGOS_PLUGIN_ON; an older Hagos only runs it when it is on.
func on() bool { return os.Getenv("HAGOS_PLUGIN_ON") != "false" }

// notice is a notification, as Hagos takes it: on a line of the watch
// hook, or on the stdin of hagos notify.
type notice struct {
	Title string `json:"title"`
	Body  string `json:"body,omitempty"`
	Page  string `json:"page,omitempty"` // in the pages folder: a tap opens it
	Sound string `json:"sound,omitempty"`
}

// world is what the plugin reads and changes outside itself. Tests
// replace it.
type world struct {
	repos     func(ctx context.Context) ([]repo, error)
	summarize func(ctx context.Context, model string, d digest) (string, error)
	prs       func(ctx context.Context, changes []repoChanges) []digestPR
	notify    func(n notice) error
	hints     func(ctx context.Context) ([]hint, error)
}

// newWorld is the real world. A watch hook notifies with a line on stdout,
// so the watch service sends it (the phone, this Mac, and the plugins
// that want notify events); a command run from a terminal asks Hagos
// notify.
func newWorld(stdout io.Writer, watching bool) *world {
	w := &world{repos: hagosRepos, summarize: claudeDigest, prs: digestPRs, notify: hagosNotify, hints: hagosHints}
	if watching {
		var mu sync.Mutex
		enc := json.NewEncoder(stdout)
		w.notify = func(n notice) error {
			mu.Lock()
			defer mu.Unlock()
			return enc.Encode(map[string]notice{"notify": n})
		}
	}
	return w
}

// hagos is the hagos that runs this plugin.
func hagos() string {
	if a := os.Getenv("HAGOS"); a != "" {
		return a
	}
	return "hagos"
}

// hagosRepos are the repos Hagos knows.
func hagosRepos(ctx context.Context) ([]repo, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, hagos(), "repos", "-o", "json")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("hagos repos: %s", firstNonEmpty(firstLine(stderr.String()), err.Error()))
	}
	var r struct {
		Repos []repo `json:"repos"`
	}
	if err := json.Unmarshal(out, &r); err != nil {
		return nil, fmt.Errorf("hagos repos -o json: %w (is Hagos older than this plugin? brew upgrade hagos, or make install)", err)
	}
	return r.Repos, nil
}

// hint is a loop or plugin whose merged PRs often needed a fix later, from
// hagos stats: maybe its PRs should be drafts.
type hint struct {
	Repo       string
	Kind, Name string // loop or plugin, and which
	Merged     int
	FixedLater int
	Percent    int
}

// hagosHints are the loops and plugins hagos stats says may be better as
// drafts. --dry-run does nothing to stats, but keeps a Hagos from before
// stats from taking it as a prompt and starting work: it only prints what
// it would do, which is no JSON.
func hagosHints(ctx context.Context) ([]hint, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, hagos(), "stats", "--dry-run", "-o", "json")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("hagos stats: %s", firstNonEmpty(firstLine(stderr.String()), err.Error()))
	}
	var st struct {
		Repos []struct {
			Repo string `json:"repo"`
			Work []struct {
				Kind       string `json:"kind"`
				Name       string `json:"name"`
				Merged     int    `json:"merged"`
				FixedLater int    `json:"fixed_later"`
				Percent    int    `json:"percent"`
				Suggest    string `json:"suggest"`
			} `json:"work"`
		} `json:"repos"`
	}
	if err := json.Unmarshal(out, &st); err != nil {
		return nil, fmt.Errorf("hagos stats -o json: %w (is Hagos older than this plugin? brew upgrade hagos, or make install)", err)
	}
	var hints []hint
	for _, r := range st.Repos {
		for _, g := range r.Work {
			if g.Suggest == "draft" {
				hints = append(hints, hint{Repo: r.Repo, Kind: g.Kind, Name: g.Name, Merged: g.Merged, FixedLater: g.FixedLater, Percent: g.Percent})
			}
		}
	}
	return hints, nil
}

// hagosNotify sends a notification with hagos notify.
func hagosNotify(n notice) error {
	data, err := json.Marshal(n)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, hagos(), "notify")
	cmd.Stdin = bytes.NewReader(data)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("hagos notify: %s", firstNonEmpty(firstLine(string(out)), err.Error()))
	}
	return nil
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// opts are the flags of the plugin's own commands: hagos digest passes
// on -o and --dry-run.
type opts struct {
	output string
	dryRun bool
	args   []string
}

func parseOpts(args []string) (opts, error) {
	var o opts
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "-o" || a == "--output":
			if i+1 == len(args) {
				return o, fmt.Errorf("%s needs a format (json)", a)
			}
			i++
			o.output = args[i]
		case strings.HasPrefix(a, "-o=") || strings.HasPrefix(a, "--output="):
			_, o.output, _ = strings.Cut(a, "=")
		case a == "-n" || a == "--dry-run":
			o.dryRun = true
		case strings.HasPrefix(a, "-") && a != "-":
			return o, fmt.Errorf("unknown flag %s\n\n%s", a, usage)
		default:
			o.args = append(o.args, a)
		}
	}
	return o, nil
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") && args[0] != "-h" && args[0] != "--help" {
		args = append([]string{"show"}, args...)
	}
	cmd := args[0]
	switch cmd {
	case "describe":
		// page: the phone app shows a link to pages/index.html.
		return json.NewEncoder(stdout).Encode(map[string]any{"hooks": []string{"watch", "doctor"}, "page": "Summary"})
	case "help", "-h", "--help":
		fmt.Fprint(stdout, usage)
		return nil
	}
	cfg, cfgErr := loadConfig()
	if cmd == "doctor" {
		return doctor(ctx, cfg, cfgErr, stdout)
	}
	if cfgErr != nil {
		return cfgErr
	}
	if err := migrate(); err != nil {
		fmt.Fprintf(stderr, "digest: %v\n", err)
	}
	o, err := parseOpts(args[1:])
	if err != nil {
		return err
	}
	if o.output != "" && (o.output != "json" || (cmd != "show" && cmd != "list" && cmd != "ls")) {
		return fmt.Errorf("unknown output format %q (supported: json, with list and show)", o.output)
	}
	switch cmd {
	case "watch":
		return watch(ctx, newWorld(stdout, true), cfg, stderr)
	case "list", "ls":
		return list(stdout, o.output == "json")
	case "show":
		return show(cfg, o, stdout)
	case "send", "now":
		return send(ctx, newWorld(stdout, false), cfg, o.dryRun, stdout)
	case "open":
		page := latestDigestPage()
		if page == "" {
			return errors.New("no digest page yet (hagos digest send makes one)")
		}
		if runtime.GOOS != "darwin" {
			fmt.Fprintln(stdout, page)
			return nil
		}
		return exec.Command("open", page).Run()
	}
	return fmt.Errorf("unknown command %q (show, list, send, open)\n\n%s", cmd, usage)
}

// watch sends the digest when its time has come since the last one. A Mac
// that slept through it sends it when it wakes.
func watch(ctx context.Context, w *world, cfg config, log io.Writer) error {
	fmt.Fprintf(log, "sends the digest at %s\n", strings.Join(cfg.At, ", "))
	warned := ""
	for {
		if err := tick(ctx, w, cfg, time.Now()); err != nil && err.Error() != warned && ctx.Err() == nil {
			warned = err.Error()
			fmt.Fprintln(log, err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(time.Minute):
		}
	}
}

// tick sends a digest when one is due.
func tick(ctx context.Context, w *world, cfg config, now time.Time) error {
	st := loadState()
	if st.Last.IsZero() {
		// Turned on just now: the first digest covers from here.
		st.Last = now
		return saveState(st)
	}
	if due := cfg.nextAt(st.Last); due.IsZero() || now.Before(due) {
		return nil
	}
	_, err := sendDigest(ctx, w, cfg, now)
	if errors.Is(err, errBusy) {
		return nil // one from a terminal; it moves Last on
	}
	return err
}

var errBusy = errors.New("a digest is being made right now; try again in a few minutes")

// sendDigest makes a digest, sends it and remembers how far it went. With
// no new commits it sends nothing. It returns the text it saved ("" for
// none).
func sendDigest(ctx context.Context, w *world, cfg config, now time.Time) (string, error) {
	unlock, err := lock()
	if err != nil {
		return "", err
	}
	if unlock == nil {
		return "", errBusy
	}
	defer unlock()
	repos, err := w.repos(ctx)
	if err != nil {
		return "", err
	}
	st := loadState()  // after the lock: another may just have sent one
	removeUnfinished() // from a run that was stopped halfway
	d := makeDigest(ctx, w, cfg, repos, st, true, digestFolder(now))
	if ctx.Err() != nil {
		// Stopped halfway: Claude did not finish. The next run makes it.
		_ = os.RemoveAll(digestFolder(now))
		return "", ctx.Err()
	}
	st.Last, st.Heads = now, d.Heads
	if err := saveState(st); err != nil {
		_ = os.RemoveAll(digestFolder(now)) // the attachments, which no .md would ever clean up
		return "", err
	}
	if d.commits() == 0 {
		return "", nil
	}
	if _, err := saveDigest(now, &d); err != nil {
		return "", err
	}
	// A tap opens the page: on the Mac the file, on the phone through the app.
	n := notice{Title: d.title(), Body: shorten(plainText(d.body()), pushLimit) + d.attachments("tap to see them"),
		Page: digestStamp(now) + "/", Sound: "Glass"}
	if err := w.notify(n); err != nil {
		fmt.Fprintf(os.Stderr, "digest: %v\n", err)
	}
	return d.fullText(now), nil
}

// send is `send`: make and send a digest now, or only print it.
func send(ctx context.Context, w *world, cfg config, dryRun bool, out io.Writer) error {
	if dryRun {
		repos, err := w.repos(ctx)
		if err != nil {
			return err
		}
		d := makeDigest(ctx, w, cfg, repos, loadState(), true, "")
		if d.commits() == 0 {
			fmt.Fprintf(out, "Nothing new since %s.\n", d.Since.Format("Mon 2 Jan 15:04"))
			return nil
		}
		printMarkdown(out, "", []byte(d.fullText(time.Now())))
		if n := d.mediaCount(); n > 0 {
			fmt.Fprintf(out, "\nThe page would get %s from the PRs.\n", plural(n, "attachment"))
		}
		return nil
	}
	fmt.Fprintln(out, "Reading the repos and writing the summary...")
	full, err := sendDigest(ctx, w, cfg, time.Now())
	if err != nil {
		return err
	}
	if full == "" {
		fmt.Fprintln(out, "Nothing new since the last digest, so nothing was sent.")
		return nil
	}
	files := digestFiles()
	if len(files) == 0 {
		fmt.Fprint(out, full)
		return nil
	}
	printMarkdown(out, files[len(files)-1], []byte(full))
	return nil
}

// list is `list [-o json]`: the saved digests, newest first.
func list(out io.Writer, asJSON bool) error {
	all := []digestInfo{}
	for _, id := range slices.Backward(digestIDs()) {
		if info, err := readDigest(id, false); err == nil {
			all = append(all, info)
		}
	}
	if asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(all)
	}
	if len(all) == 0 {
		fmt.Fprintln(out, "No digest yet.")
		return nil
	}
	tw := tabwriter.NewWriter(out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "DIGEST\tCHANGES\tSUMMARY")
	for _, d := range all {
		fmt.Fprintf(tw, "%s\t%s\t%s\n", d.ID, orDash(d.Title), truncate(orDash(d.Summary), 80))
	}
	return tw.Flush()
}

// show is `show [id] [-o json]`: the last digest, or one by its id.
func show(cfg config, o opts, out io.Writer) error {
	if len(o.args) > 1 {
		return fmt.Errorf("show takes one digest id, not %d", len(o.args))
	}
	if len(o.args) == 1 || o.output == "json" {
		// One digest by its id; -o json without one is the newest.
		ids := digestIDs()
		id := ""
		switch {
		case len(o.args) == 1:
			id = o.args[0]
		case len(ids) > 0:
			id = ids[len(ids)-1]
		default:
			return errors.New("no digest yet")
		}
		info, err := readDigest(id, true)
		if err != nil {
			return err
		}
		if o.output == "json" {
			enc := json.NewEncoder(out)
			enc.SetIndent("", "  ")
			return enc.Encode(info)
		}
		path := filepath.Join(pagesDir(), id+".md")
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		printMarkdown(out, path, data)
		return nil
	}
	files := digestFiles()
	if len(files) == 0 {
		if !on() {
			fmt.Fprintln(out, "No digest yet. Add [plugins.digest] to ~/.config/hagos/config.toml (hagos config edit) to get one each morning.")
		} else {
			fmt.Fprintf(out, "No digest yet. The first comes %s.\n", nextDigest(cfg, time.Now()))
		}
		return nil
	}
	data, err := os.ReadFile(files[len(files)-1])
	if err != nil {
		return err
	}
	printMarkdown(out, files[len(files)-1], data)
	if on() {
		fmt.Fprintf(out, "\nNext: %s\n", nextDigest(cfg, time.Now()))
	}
	return nil
}

// nextDigest says when the next digest is due.
func nextDigest(cfg config, now time.Time) string {
	from := loadState().Last
	if from.IsZero() {
		from = now
	}
	next := cfg.nextAt(from)
	if next.IsZero() {
		return "never (check at and days)"
	}
	if !next.After(now) {
		return "as soon as the watch service runs"
	}
	return next.Format("Mon 2 Jan 15:04")
}

// doctorLine is one line of `doctor`, as hagos doctor reads it.
type doctorLine struct {
	OK   bool   `json:"ok"`
	Text string `json:"text"`
	Fix  string `json:"fix,omitempty"`
}

func doctor(ctx context.Context, cfg config, cfgErr error, out io.Writer) error {
	var lines []doctorLine
	if cfgErr != nil {
		lines = append(lines, doctorLine{Text: cfgErr.Error(), Fix: "hagos config edit"})
	} else {
		lines = append(lines, doctorLine{OK: true, Text: "next digest: " + nextDigest(cfg, time.Now())})
	}
	if _, err := exec.LookPath("claude"); err != nil {
		lines = append(lines, doctorLine{Text: "claude is not on the PATH, so the digest only lists the commits", Fix: "install Claude Code"})
	}
	if _, err := exec.LookPath("gh"); err != nil {
		lines = append(lines, doctorLine{Text: "gh is not on the PATH, so the digest has no pictures from the PRs", Fix: "brew install gh"})
	}
	if repos, err := hagosRepos(ctx); err != nil {
		lines = append(lines, doctorLine{Text: err.Error(), Fix: "brew upgrade hagos, or make install (Hagos and its plugins from the same build)"})
	} else {
		n := len(digestRepos(cfg, repos))
		lines = append(lines, doctorLine{OK: n > 0, Text: plural(n, "repo") + " to read", Fix: "check repos in [plugins.digest], or repos_dirs"})
	}
	enc := json.NewEncoder(out)
	for _, l := range lines {
		if err := enc.Encode(l); err != nil {
			return err
		}
	}
	return nil
}

// printMarkdown shows Markdown, rendered by Glow when it is installed and
// the output is a terminal, else as it is. GLAMOUR_STYLE picks the style
// (default dark).
func printMarkdown(out io.Writer, path string, data []byte) {
	width := terminalWidth()
	if glow, err := exec.LookPath("glow"); err == nil && width > 0 && out == os.Stdout {
		if path == "" {
			tmp, err := os.CreateTemp("", "hagos-digest-*.md")
			if err == nil {
				defer os.Remove(tmp.Name())
				_, _ = tmp.Write(data)
				tmp.Close()
				path = tmp.Name()
			}
		}
		if path != "" {
			style := firstNonEmpty(os.Getenv("GLAMOUR_STYLE"), "dark")
			var buf bytes.Buffer
			// To a buffer, not the terminal: there glow asks for its colors
			// and waits for an answer not every terminal gives.
			cmd := exec.Command(glow, "-s", style, "-w", strconv.Itoa(min(width, 100)), path)
			cmd.Stdout = &buf
			if cmd.Run() == nil && buf.Len() > 0 {
				_, _ = out.Write(buf.Bytes())
				return
			}
		}
	}
	_, _ = out.Write(data)
}

// terminalWidth is the width of the terminal on stdout, 0 when it is not one.
func terminalWidth() int {
	var ws struct{ Row, Col, X, Y uint16 }
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, os.Stdout.Fd(), syscall.TIOCGWINSZ, uintptr(unsafe.Pointer(&ws)))
	if errno != 0 {
		return 0
	}
	return int(ws.Col)
}

// --- small helpers ---

func firstNonEmpty(s ...string) string {
	for _, v := range s {
		if v != "" {
			return v
		}
	}
	return ""
}

func orDash(s string) string { return firstNonEmpty(s, "-") }

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}

func indent(s string) string {
	return "  " + strings.ReplaceAll(strings.TrimRight(s, "\n"), "\n", "\n  ")
}

// truncate shortens s to at most n runes.
func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return strings.TrimSpace(string(r[:n-1])) + "…"
}

// slugify is s in lower case letters, digits and dashes, at most n bytes.
func slugify(s string, n int) string {
	var b strings.Builder
	dash := false
	for _, c := range strings.ToLower(s) {
		if 'a' <= c && c <= 'z' || '0' <= c && c <= '9' {
			b.WriteRune(c)
			dash = false
		} else if !dash {
			b.WriteByte('-')
			dash = true
		}
	}
	out := strings.Trim(b.String(), "-")
	if len(out) > n {
		out = strings.TrimRight(out[:n], "-")
	}
	return out
}

// ghError is the first line gh printed on stderr, or the error.
func ghError(err error) string {
	if ee, ok := errors.AsType[*exec.ExitError](err); ok && len(ee.Stderr) > 0 {
		return firstLine(string(ee.Stderr))
	}
	return err.Error()
}

// writeFileAtomic writes the file whole or not at all.
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
