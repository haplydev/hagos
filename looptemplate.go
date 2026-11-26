package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// makeLoopTemplate is loop add for a loop that does not exist yet: when r
// has no loop called name and there is no template for it, it asks what
// the loop should do, and Claude or Antigravity writes the template in
// ~/.config/agentctl/loops. Without either CLI it does nothing, and
// turnLoop says how to write one by hand.
func makeLoopTemplate(r *Repo, name string) error {
	cfg, err := loadConfig(r)
	if err != nil {
		return err
	}
	if _, ok := cfg.Loops[name]; ok {
		return nil
	}
	if _, err := os.Stat(loopTemplatePath(name)); err == nil {
		return nil
	}
	if helperHarness(cfg) == "" {
		return nil
	}
	if err := checkLoopName(name); err != nil {
		return err
	}

	fmt.Printf("%s has no loop called %s, and there is no template for it.\nWhat should it do? ", r.Name, name)
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	want := strings.TrimSpace(line)
	if want == "" {
		return errors.New("nothing changed")
	}

	text, err := draftLoopTemplate(context.Background(), r, name, want, os.Stdout)
	if err != nil {
		return err
	}
	fmt.Printf("\nDraft for %s:\n\n%s\n\n", tilde(loopTemplatePath(name)), indent(text))
	if !confirm("Write it and turn it on for " + r.Name + "?") {
		return errors.New("nothing changed")
	}
	_, err = saveLoopTemplate(name, text)
	return err
}

func loopTemplatePath(name string) string {
	return filepath.Join(configHome(), "loops", name+".md")
}

func checkLoopName(name string) error {
	if name == "" || slugify(name, 30) != name {
		return fmt.Errorf("%q cannot be the name of a loop: use lowercase letters, digits and dashes", name)
	}
	return nil
}

// checkNewLoop says why r cannot get a new template called name: a bad
// name, a loop or template by that name, or no CLI to write it.
func checkNewLoop(r *Repo, name string) error {
	if err := checkLoopName(name); err != nil {
		return err
	}
	cfg, err := loadConfig(r)
	if err != nil {
		return err
	}
	if _, ok := cfg.Loops[name]; ok {
		return fmt.Errorf("%s already has a loop called %s", r.Name, name)
	}
	if _, err := os.Stat(loopTemplatePath(name)); err == nil {
		return fmt.Errorf("there is a template called %s already: %s", name, tilde(loopTemplatePath(name)))
	}
	if helperHarness(cfg) == "" {
		return errors.New("claude or agy is not on PATH, and one of them writes the template")
	}
	return nil
}

// draftLoopTemplate asks Claude or Antigravity, in r, for a template for a
// loop that does what want says. When the draft is not valid, it asks once
// more with the problem. out gets what goes on.
func draftLoopTemplate(ctx context.Context, r *Repo, name, want string, out io.Writer) (string, error) {
	cfg, _ := loadConfig(r)
	helper := helperHarness(cfg)
	if helper == "" {
		helper = "claude"
	}
	prompt := loopTemplatePrompt(r, name, want)
	fmt.Fprintf(out, "Asking %s to write the template...\n", helperDisplayName(helper))
	var text string
	var lastErr error
	for attempt := 1; attempt <= 2; attempt++ {
		answer, err := askHelper(ctx, helper, r.Primary, prompt, out)
		if err != nil {
			return "", err
		}
		text = extractTemplate(answer)
		if lastErr = checkTemplate(text); lastErr == nil {
			return text, nil
		}
		fmt.Fprintf(out, "The draft had a problem (%v); asking for a fix...\n", lastErr)
		prompt += "\n\nYour previous answer was:\n\n" + text + "\nIt has this problem: " + lastErr.Error() + "\nAnswer again with the corrected file only."
	}
	return "", fmt.Errorf("could not get a valid template: %w\n\n%s", lastErr, text)
}

// saveLoopTemplate writes a new template, and never over one that is
// there.
func saveLoopTemplate(name, text string) (string, error) {
	path := loopTemplatePath(name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if os.IsExist(err) {
		return "", fmt.Errorf("there is a template called %s already: %s", name, tilde(path))
	}
	if err != nil {
		return "", err
	}
	if _, err := f.WriteString(text); err != nil {
		f.Close()
		return "", err
	}
	return path, f.Close()
}

// extractTemplate takes the file out of Claude's answer, without a fence
// around it.
func extractTemplate(out string) string {
	s := strings.TrimSpace(out)
	if strings.HasPrefix(s, "```") && strings.HasSuffix(s, "```") {
		_, s, _ = strings.Cut(s, "\n")
		s = strings.TrimSpace(strings.TrimSuffix(s, "```"))
	}
	return s + "\n"
}

// checkTemplate makes sure a template has valid defaults, a schedule and a
// prompt.
func checkTemplate(text string) error {
	front, prompt := splitFrontMatter(text)
	if front == "" {
		return errors.New("it must start with the settings between +++ lines")
	}
	if strings.TrimSpace(prompt) == "" {
		return errors.New("there is no prompt after the +++ lines")
	}
	l, err := parseTemplate(front)
	if err != nil {
		return err
	}
	if l.Every == "" && len(l.At) == 0 {
		return errors.New("it needs every or at")
	}
	if len(l.Days) > 0 && len(l.At) == 0 {
		return errors.New("days needs at")
	}
	return nil
}

func loopTemplatePrompt(r *Repo, name, want string) string {
	var examples []string
	for _, n := range loopTemplateNames() {
		if data, err := os.ReadFile(filepath.Join(configHome(), "loops", n+".md")); err == nil && len(examples) < 3 {
			examples = append(examples, fmt.Sprintf("loops/%s.md:\n\n%s", n, strings.TrimSpace(string(data))))
		}
	}
	others := ""
	if len(examples) > 0 {
		others = "\n\nTemplates this user already has (follow their style where it fits):\n\n" + strings.Join(examples, "\n\n")
	}
	return fmt.Sprintf(`You are writing a loop template for agentctl. The user wants a loop called %[1]q. In their words, it should:

%[2]s

How loops work: the agentctl watch service runs a loop on a timer. Each run is a coding agent in a new git worktree of the repo, which gets the template's prompt. agentctl adds to the prompt by itself, so do not repeat it: the results of the last runs and the loop's open PRs (so a run does not do the same work again), and how to finish (write the result to %[3]s, then open a PR with agentctl ship, or remove the worktree when there was nothing to do).

The template is ~/.config/agentctl/loops/%[1]s.md. It starts with the loop's settings as TOML between +++ lines, then the prompt:

+++
every = "72h"
max_waiting = 1
backoff = true
+++
Find and make small UX improvements in this product...

Settings (leave out the ones where the default is right):
- every = "2h" (a duration of 1m or more), or at = ["07:00", "14:00"] (times of day). One of them is needed. Pick what fits the task: not more often than there is new work to find.
- days = ["sat"] (only with at): the days it runs, from mon, tue, wed, thu, fri, sat, sun. Default: every day. For a job once a week, use at and days, not every = "168h", which has no fixed day or time.
- backoff = true: each run in a row that finds nothing doubles the wait (up to 8x). With at, it skips times: a nightly loop runs every 2nd, 4th, then 8th night.
- max_open (default 1): runs busy at the same time.
- max_waiting (default 3): open PRs and unread reports from this loop; while there are this many, no new run starts.
- ship: true (default) opens a ready PR, "draft" a draft PR, false makes a report: no code and no PR. Use false when the user wants to know something, not to change code.
- free_at: when a run stops being busy: "pr" (default) when its PR is out, "idle" when its first turn ended, "gone" when its worktree is removed.
- harness: the agent CLI: %[6]s (default: the repo's harness). Only set it when the user asks.
- model and effort: the model as provider/model (anthropic/fable, anthropic/opus, anthropic/sonnet, anthropic/haiku, google/gemini-4-neon, openai/<name>; claude-code runs anthropic models, codex openai, antigravity google/anthropic/openai, %[7]s any) and how hard it thinks (claude-code and antigravity: low, medium, high, xhigh, max). Default: the harness's own. Only set them when the user asks.

The prompt tells the agent what to do in one run: what to look for, how to pick one thing, how big a change may be, and when there is nothing to do. One run does one piece of work. Write it short and plain.

The template is made for the repo in the current directory (%[4]s), and may be used for other repos too. Look at the repo only as much as you need to write a good prompt; keep the prompt general unless the task is about this repo only.%[5]s

Answer with only the content of the file, starting with the +++ line.`,
		name, want, loopResultFile, r.Name, others, strings.Join(harnessNames(), ", "), strings.Join(anyProvider(), ", "))
}
