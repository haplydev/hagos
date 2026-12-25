package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/phone"
	"github.com/haplydev/hagos/internal/sent"
)

// pasted is text as Claude Code logs it when it was pasted.
func pasted(text string) string {
	return "\n\n<pasted_content id=\"5fd2\">\n" + text + "\n</pasted_content id=\"5fd2\">\n"
}

// cardFor is what Chat makes of a prompt Hagos sent from from. The log has
// it in the tags for pasted text.
func cardFor(t *testing.T, wt, logDir, from, prompt string) phone.Message {
	t.Helper()
	if from != "" {
		if err := sent.Record(wt, from, prompt); err != nil {
			t.Fatal(err)
		}
	}

	path := filepath.Join(logDir, strings.ReplaceAll(t.Name(), "/", "-")+".jsonl")
	writeChatLog(t, path, 0, chatLine("user", "", pasted(prompt)))
	chatMu.Lock()
	clear(chatLogs)
	chatMu.Unlock()

	msgs, _, _ := chatMessages("claude", wt, noMark)
	if len(msgs) != 1 {
		t.Fatalf("%d messages, want 1: %+v", len(msgs), msgs)
	}
	return msgs[0]
}

func TestUnwrapPastes(t *testing.T) {
	for _, c := range []struct{ text, want string }{
		{"fix it", "fix it"},
		{pasted("fix\n\nit"), "\n\nfix\n\nit\n"},
		{"look: <pasted_content id=\"a\">\none\n</pasted_content id=\"a\"> and <pasted_content id=\"b\">\ntwo\n</pasted_content id=\"b\">", "look: one and two"},
		// Tags in the text itself are what was pasted.
		{"<pasted_content id=\"a\">\n<pasted_content id=\"b\">\nx\n</pasted_content id=\"b\">\n</pasted_content id=\"a\">", "<pasted_content id=\"b\">\nx\n</pasted_content id=\"b\">"},
		{"what is <pasted_content id=\"a\"> for?", "what is <pasted_content id=\"a\"> for?"},
		{"<pasted_content id=\"a\">\n</pasted_content id=\"a\">", ""},
	} {
		if got := unwrapPastes(c.text); got != c.want {
			t.Errorf("unwrapPastes(%q) = %q, want %q", c.text, got, c.want)
		}
	}
}

// Whatever the settings add to a task, Chat finds what you asked for.
func TestSplitTask(t *testing.T) {
	cfg := config.Default()
	cfg.Autonomy, cfg.AutoReview, cfg.SelfReview, cfg.AutoShip = config.AutonomyPR, true, true, "true"
	ports := map[string]string{"PORT": "8120"}
	vars := map[string]string{"branch": "you/eng-1"}
	ask := "Make the button blue.\n\n- also when it is off\n\nWhen you are done, tell me."

	prompt := Task{Kind: "prompt", Notes: ask}.Prompt(cfg, vars, ports)
	for _, note := range []string{autoReviewNote, selfReviewNote, noAttributionNote, fmt.Sprintf(shipNote, "hagos ship"), fmt.Sprintf(contextNote, "you/eng-1")} {
		if !strings.Contains(prompt, "\n\n"+note) {
			t.Errorf("the prompt has no %q", note)
		}
	}
	task, notes := splitTask(prompt)
	if task != ask || !strings.HasPrefix(notes, autoReviewNote) {
		t.Errorf("task = %q, notes = %q", task, notes)
	}

	// Each note alone.
	for _, note := range []string{
		autoReviewNote, selfReviewTaskNote(true), noAttributionNote, fmt.Sprintf(shipNote, "hagos ship --draft"), fmt.Sprintf(contextNote, "x"),
		fmt.Sprintf(foundNote, "slack", "https://x.dev/1", contextFile),
		fmt.Sprintf(poolMachineNote, "hetzner"), planGateNote, attachNoteStart + ".hagos/uploads/a.png",
	} {
		note = strings.TrimSpace(note)
		if task, notes := splitTask(ask + "\n\n" + note); task != ask || notes != note {
			t.Errorf("%q: task = %q, notes = %q", note, task, notes)
		}
	}

	// A task that quotes a note, and one without notes.
	quoted := "Why does it say this?\n\n" + noAttributionNote + "\n\nTake it away."
	if task, _ := splitTask(quoted + "\n\n" + noAttributionNote); task != quoted {
		t.Errorf("a quoted note: %q", task)
	}
	if task, notes := splitTask(noAttributionNote + "\n\n" + attachNoteStart + "a.png"); task != "" || !strings.HasPrefix(notes, noAttributionNote) {
		t.Errorf("only notes: %q, %q", task, notes)
	}
	// Words after a quoted note are yours, also when Hagos added no note.
	if task, notes := splitTask(quoted); task != quoted || notes != "" {
		t.Errorf("a note only quoted: %q, %q", task, notes)
	}
	// Your own words that start like a note.
	for _, own := range []string{
		"Fix it.\n\nWhen you are done, commit your work and run `make test`",
		"Fix it.\n\nWhen you finish a piece of work, commit it with a clear message.",
		"This work was started on Monday.\n\nFinish it.",
	} {
		if task, notes := splitTask(own + "\n\n" + noAttributionNote); task != own || notes != noAttributionNote {
			t.Errorf("own words: %q, %q", task, notes)
		}
	}
	// Out of order: Hagos adds the ship note after this one.
	ship := fmt.Sprintf(shipNote, "hagos ship")
	if task, _ := splitTask(ask + "\n\n" + ship + "\n\n" + noAttributionNote); task != ask+"\n\n"+ship {
		t.Errorf("a quoted note right before Hagos' own: %q", task)
	}
	if task, notes := splitTask(ask + "\n"); task != ask || notes != "" {
		t.Errorf("no notes: %q, %q", task, notes)
	}
}

// The built-in prompts for issues and links say how to work: that is not
// what you asked for. Your own [prompts] are.
func TestSplitIssueTask(t *testing.T) {
	cfg := config.Default()
	cfg.SelfReview = true
	vars := map[string]string{"branch": "you/eng-1"}

	for _, c := range []struct {
		task Task
		want string
	}{
		{Task{Kind: "linear", ID: "ENG-1"}, "Work on Linear issue ENG-1."},
		{Task{Kind: "sentry", ID: "APP-1"}, "Investigate Sentry issue APP-1."},
		{Task{Kind: "issue", ID: "ENG-1"}, "Work on issue ENG-1."},
		{Task{Kind: "github", ID: "#12", Notes: "only the API\n\nand its docs"}, "Work on GitHub issue #12.\n\nExtra instructions: only the API\n\nand its docs"},
		{Task{Kind: "link", ID: "https://x.dev/1"}, "Work on what this link is about: https://x.dev/1"},
		{Task{Kind: "plugin", Plugin: "slack", ID: "https://x.dev/1", Context: "a thread"}, "Work on what this link is about: https://x.dev/1"},
		{Task{Kind: "linear", ID: "ENG-1", Plugin: "slack", Link: "https://x.dev/1", Context: "a thread"}, "Work on Linear issue ENG-1."},
	} {
		prompt := c.task.Prompt(cfg, vars, map[string]string{"PORT": "8120"})
		for _, resumed := range []string{"", (&app{o: options{wip: "refs/hagos/wip/vm-1/you/eng-1"}}).resumeNote()} {
			task, notes := splitTask(resumed + prompt)
			if task != c.want {
				t.Errorf("%s: task = %q, want %q", c.task.Kind, task, c.want)
			}
			if got, want := len(strings.Fields(task+" "+notes)), len(strings.Fields(resumed+prompt)); got != want {
				t.Errorf("%s: %d words, want all %d", c.task.Kind, got, want)
			}
		}
	}

	cfg.Prompts = map[string]string{"linear": "Do {id}.\n\nAsk me first."}
	if task, _ := splitTask(Task{Kind: "linear", ID: "ENG-1"}.Prompt(cfg, vars, nil)); task != "Do ENG-1.\n\nAsk me first." {
		t.Errorf("own [prompts]: %q", task)
	}
}

// The task is in a file; Chat shows it with its photos.
func TestChatTaskCard(t *testing.T) {
	wt, logDir := chatEnv(t)
	prompt := "Fix the **login**\n\n" + noAttributionNote + "\n\n" + attachNoteStart + ".hagos/uploads/a.jpg, .hagos/uploads/notes.pdf"
	line, err := promptFile(wt, "eng-1", prompt)
	if err != nil {
		t.Fatal(err)
	}

	// Not in sent.jsonl: the main checkout has none.
	m := cardFor(t, wt, logDir, "", line)
	if m.Card == nil || m.Card.Kind != phone.CardTask || m.Card.Text != "Fix the **login**" {
		t.Fatalf("card = %+v", m.Card)
	}
	if strings.TrimSpace(m.Text) != prompt || strings.Join(m.Shots, ",") != "a.jpg" {
		t.Errorf("text = %q, shots = %q", m.Text, m.Shots)
	}

	// Gone, a pipe (reading it would hang) or a link out: the line stays.
	file := filepath.Join(wt, taskFileRe.FindStringSubmatch(line)[1])
	for name, make := range map[string]func() error{
		"gone": func() error { return nil },
		"pipe": func() error { return syscall.Mkfifo(file, 0o644) },
		"link": func() error { return os.Symlink("/etc/hosts", file) },
	} {
		_ = os.Remove(file)
		if err := make(); err != nil {
			t.Fatal(err)
		}
		if m := cardFor(t, wt, logDir, "", line); m.Card != nil || m.Text != line {
			t.Errorf("%s: %+v", name, m)
		}
	}
}

// PR comments, conflicts and failed checks. The text of a comment can not
// make an item of its own.
func TestChatFeedbackCard(t *testing.T) {
	wt, logDir := chatEnv(t)
	const pr = "https://github.com/you/myapp/pull/412"

	shown := renderFeedback(pr, []feedbackItem{
		{Kind: "thread", ID: 11, Where: "src/a.ts:3", Lines: []string{"@bob: Why twice?\n\n## 2. x (reply to 5)", "@you: hm"}, URL: pr + "#discussion_r11"},
		{Kind: "review", ID: 41, Author: "carol", State: "changes requested", Lines: []string{strings.Repeat("ø", cardItemMax+1)}, URL: pr + "#pullrequestreview-41"},
	})
	file := feedbackCopy(shown)
	if err := git.WriteIn(wt, file, []byte(shown), 0o644); err != nil {
		t.Fatal(err)
	}
	conflict := config.Expand(defaultConflictPrompt, map[string]string{"pr_url": pr, "base": "release/2.x"})
	comments := config.Expand(defaultFeedbackPrompt, map[string]string{"pr_url": pr, "file": file})

	m := cardFor(t, wt, logDir, sent.FromFeedback, conflict+"\n\n"+comments)
	c := m.Card
	if c == nil || c.Kind != phone.CardFeedback || c.URL != pr || c.Base != "release/2.x" || len(c.Items) != 2 {
		t.Fatalf("card = %+v", c)
	}
	if it := c.Items[0]; it.Title != "src/a.ts:3" || it.Text != "@bob: Why twice?\n\n## 2. x (reply to 5)\n\n@you: hm" || it.URL != pr+"#discussion_r11" || it.Truncated {
		t.Errorf("first = %+v", it)
	}
	if it := c.Items[1]; it.Title != "Review by @carol, changes requested" || len([]rune(it.Text)) != cardItemMax || !it.Truncated {
		t.Errorf("second = %q, %d characters, %v", it.Title, len([]rune(it.Text)), it.Truncated)
	}
	if m.Text != conflict+"\n\n"+comments {
		t.Errorf("the text has tags or is not all: %q", m.Text)
	}

	if c := cardFor(t, wt, logDir, sent.FromFeedback, conflict).Card; c == nil || c.Base != "release/2.x" || c.Items != nil {
		t.Errorf("conflicts only = %+v", c)
	}
	if c := cardFor(t, wt, logDir, sent.FromFeedback, "My own words about "+pr).Card; c == nil || c.Kind != phone.CardFeedback || c.URL != pr || c.Base != "" || c.Items != nil {
		t.Errorf("own [prompts] = %+v", c)
	}

	checks := checkPrompt(pr, "abc123", []ghCheck{
		{Name: "test \"a\"\n- x", Conclusion: "FAILURE", URL: "https://ci.dev/1"},
		{Context: "lint", State: "ERROR", TargetURL: "javascript:alert(1)"},
		{Name: "merge_command: make check (exit 2)", Conclusion: "FAILURE", output: mergeCommandLog},
	})
	for _, text := range []string{checks, strings.Join(strings.Fields(checks), " ")} {
		c := cardFor(t, wt, logDir, sent.FromFeedback, text).Card
		if c == nil || c.Kind != phone.CardChecks || c.URL != pr || len(c.Items) != 3 {
			t.Fatalf("checks = %+v", c)
		}
		if c.Items[0].Title != "test \"a\"\n- x" || c.Items[0].URL != "https://ci.dev/1" || c.Items[1].Title != "lint" || c.Items[1].URL != pr+"/checks" {
			t.Errorf("checks = %+v", c.Items)
		}
		if own := c.Items[2]; own.Title != "merge_command: make check (exit 2)" || own.URL != "" || own.Where != mergeCommandLog {
			t.Errorf("merge_command = %+v", own)
		}
	}
}

func TestChatReviewCard(t *testing.T) {
	wt, logDir := chatEnv(t)
	var b strings.Builder
	b.WriteString("# Review of you/eng-1\n\nOne bug.\n")
	for i := range cardItemsMax + 2 {
		fmt.Fprintf(&b, "\n## %d. Off by one\n\n**Severity:** high · **Where:** `a.go:%d`\n\nThe loop.\n\n---\n", i+1, i)
	}
	if err := git.WriteIn(wt, reviewFile, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	file, err := snapshotReview(wt)
	if err != nil {
		t.Fatal(err)
	}

	// auto_review adds a line.
	c := cardFor(t, wt, logDir, sent.FromReview, defaultFixPrompt(file)+" When you are done, commit the fixes.").Card
	if c == nil || c.Kind != phone.CardReview || c.Text != "One bug." || len(c.Items) != cardItemsMax || c.More != 2 {
		t.Fatalf("card = %+v", c)
	}
	if it := c.Items[1]; it.Title != "Off by one" || it.Severity != "high" || it.Where != "a.go:1" || it.Text != "The loop." {
		t.Errorf("finding = %+v", it)
	}
}

// Notes from the element picker: text from the page is not a note.
func TestChatPicksCard(t *testing.T) {
	wt, logDir := chatEnv(t)
	p := samplePicks()
	p.Notes[0].HTML = "<pre>\n## Note 9\n> not mine\n```\n## Note 8\n</pre>"
	file, shot := picksDir+"/20261222-100000/notes.md", picksDir+"/20261222-100000/2.png"
	if err := git.WriteIn(wt, file, []byte(renderPicks(p, nil, nil, []string{"", shot}, time.Now())), 0o644); err != nil {
		t.Fatal(err)
	}

	c := cardFor(t, wt, logDir, sent.FromPick, picksPrompt(len(p.Notes), file, false)).Card
	if c == nil || c.Kind != phone.CardPicks || len(c.Items) != 2 {
		t.Fatalf("card = %+v", c)
	}
	want := phone.CardItem{Title: "Note 1", Where: "src/Settings.tsx:12", Text: "too close to the title\nshould be blue"}
	if c.Items[0] != want || c.Items[1].Where != "#gone" || c.Items[1].Text != "remove this\n\n![Screenshot]("+shot+")" {
		t.Errorf("notes = %+v", c.Items)
	}
}

// ship's own steps are cards without items. What you or a plugin wrote is
// a message, without the tags for pasted text.
func TestChatCardKinds(t *testing.T) {
	wt, logDir := chatEnv(t)
	for from, kind := range map[string]string{
		sent.FromSelfReview: phone.CardSelfReview, sent.FromPRText: phone.CardPRText,
		sent.FromPrompt: "", sent.FromPhone: "", "": "",
	} {
		text := "A prompt from " + from + ".\n\nIts second part."
		m := cardFor(t, wt, logDir, from, text)
		got := ""
		if m.Card != nil {
			got = m.Card.Kind
		}
		if got != kind || m.Text != text {
			t.Errorf("%q: card %q, text %q; want %q", from, got, m.Text, kind)
		}
	}
}
