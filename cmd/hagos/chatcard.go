package main

import (
	"errors"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/phone"
	"github.com/haplydev/hagos/internal/sent"
)

// Many prompts in a session log are not yours: Hagos wrote them, and most
// only name a file ("They are in .hagos/pr-feedback-58c174ee.md"). Chat
// shows those as cards with what is in the file: your task, the comments
// on the PR, the reviewer's findings. sent.jsonl says which prompts Hagos
// sent. The files have a hash of their content in the name (or the time of
// one send), so a card still shows what that prompt was about after the
// next one.

const (
	cardFileMax  = 1 << 20 // bytes of a file a card is made from
	cardItemsMax = 30      // items in one card
	cardItemMax  = 4000    // characters of one item
	cardTextMax  = 16000   // characters of all items in one card
)

var (
	taskFileRe     = regexp.MustCompile(`^Your task is in (\.hagos/prompt-[\w.-]+\.md)\. Read it and do what it says\.$`)
	feedbackFileRe = regexp.MustCompile(`\.hagos/pr-feedback-[0-9a-f]+\.md`)
	reviewCopyRe   = regexp.MustCompile(`\.hagos/review-[0-9a-f]+\.md`)
	picksFileRe    = regexp.MustCompile(regexp.QuoteMeta(picksDir) + `/[\w-]+/notes\.md`)
	commentsFileRe = regexp.MustCompile(regexp.QuoteMeta(commentsDir) + `/[\w-]+\.md`)
	pullURLRe      = regexp.MustCompile(`https://[^\s/]+/[\w.-]+/[\w.-]+/pull/\d+`)

	// What defaultConflictPrompt says.
	conflictBaseRe = regexp.MustCompile(`Your pull request \S+ has merge conflicts with (\S+)\. Fix them now`)
	// A check in checkPrompt. The mux may have made its lines one.
	failedCheckRe = regexp.MustCompile(`- ("(?:[^"\\]|\\.)*") \((\w+)\) ("(?:[^"\\]|\\.)*")`)

	feedbackHeadingRe = regexp.MustCompile(`^## \d+\. (.*) \(reply to \d+\)$`)
	escapedHeadingRe  = regexp.MustCompile(`(?m)^( {0,3})\\#`) // noHeadings
	webLinkRe         = regexp.MustCompile(`^https?://\S+$`)
	pickShotRe        = regexp.MustCompile(`^Screenshot: ` + regexp.QuoteMeta(picksDir) + `/[\w-]+/\d+\.png$`)
	noteHeadingRe     = regexp.MustCompile(`^## (?:Note|Comment) \d+$`)
	fenceRe           = regexp.MustCompile("^`{3,}")
)

// addCard gives msg a card when Hagos wrote it. Without the file the
// prompt names, or for a prompt you or a plugin wrote (hagos prompt, the
// phone's actions), msg stays as it is.
func (c *chatLog) addCard(msg *phone.Message) {
	// A task in the main checkout is not in sent.jsonl.
	if m := taskFileRe.FindStringSubmatch(msg.Text); m != nil {
		if prompt := readCardFile(c.dir, m[1]); prompt != "" {
			addTaskCard(msg, prompt)
		}
		return
	}

	if c.sources == nil {
		c.sources = sent.Sources(c.dir)
	}
	switch c.sources[sent.Hash(msg.Text)] {
	case sent.FromFeedback:
		msg.Card = feedbackCard(c.dir, msg.Text)
	case sent.FromReview:
		card := &phone.Card{Kind: phone.CardReview}
		if file := reviewCopyRe.FindString(msg.Text); file != "" {
			rv := parseReview(readCardFile(c.dir, file))
			card.Text, _ = chatText(rv.Verdict)
			card.Items = reviewItems(rv)
		}
		msg.Card = card
	case sent.FromSelfReview:
		msg.Card = &phone.Card{Kind: phone.CardSelfReview}
	case sent.FromPRText:
		msg.Card = &phone.Card{Kind: phone.CardPRText}
	case sent.FromPick:
		msg.Card = &phone.Card{Kind: phone.CardPicks, Items: noteItems(readCardFile(c.dir, picksFileRe.FindString(msg.Text)))}
	case sent.FromComments:
		msg.Card = &phone.Card{Kind: phone.CardComments, Items: noteItems(readCardFile(c.dir, commentsFileRe.FindString(msg.Text)))}
	}
	if msg.Card != nil {
		limitItems(msg.Card)
	}
}

// addTaskCard makes msg the task prompt an agent started with. What was
// asked for comes first in its text, so the app can fold the rest.
func addTaskCard(msg *phone.Message, prompt string) {
	task, notes := splitTask(prompt)
	card := &phone.Card{Kind: phone.CardTask}
	card.Text, _ = chatText(task)
	msg.Text, msg.Card = strings.TrimSpace(task+"\n\n"+notes), card

	// The attach note is the last one.
	if i := strings.LastIndex(notes, attachNoteStart); i >= 0 {
		for _, m := range phone.UploadRe.FindAllStringSubmatch(notes[i:], -1) {
			msg.Shots = append(msg.Shots, m[1])
		}
	}
}

// taskNotes find the notes Hagos adds after a task, in the order it adds
// them (Task.Prompt, attachNote). Each is one paragraph; the self review's
// has its list in a second one.
var taskNotes = func() []*regexp.Regexp {
	var notes []*regexp.Regexp
	for _, start := range []string{foundNote, autoReviewNote, selfReviewNote, noAttributionNote, shipNote, contextNote, poolNote, planGateNote, pieceNoteStart, leadNoteStart, attachNoteStart} {
		notes = append(notes, noteRe(start))
	}
	return notes
}()

var resumeNoteRe = noteRe(resumeNoteStart)

// noteRe matches a paragraph that starts with the format start.
func noteRe(start string) *regexp.Regexp {
	return regexp.MustCompile("^" + strings.ReplaceAll(regexp.QuoteMeta(start), "%s", `[^\n]+`))
}

// taskTemplates match the built-in prompts for issues and links: what the
// work is about, and then a paragraph on how to do it.
var taskTemplates = func() []*regexp.Regexp {
	placeholder := regexp.MustCompile(`\\\{\w+\\\}`)
	var out []*regexp.Regexp
	for _, tmpl := range defaultPrompts {
		about, how, ok := strings.Cut(tmpl, "\n\n")
		if !ok {
			continue // only {notes}: your words
		}
		line := func(text string) string {
			return "(" + placeholder.ReplaceAllLiteralString(regexp.QuoteMeta(text), `[^\n]+`) + ")"
		}
		out = append(out, regexp.MustCompile("^"+line(about)+"\n\n"+line(how)+`(?:\n\n|$)`))
	}
	return out
}()

// splitTask splits a task prompt in what was asked for and what Hagos adds:
// the notes after it, how to work on an issue, and the note that the work
// was started before. A note counts only at the end, and in the order Hagos
// adds them, so a task can quote one.
func splitTask(prompt string) (task, notes string) {
	parts := strings.Split(strings.TrimSpace(prompt), "\n\n")
	end := len(parts)
	for last := len(taskNotes); end > 0; {
		start := end - 1
		if start > 0 && strings.HasPrefix(parts[start], "- ") && strings.HasPrefix(parts[start-1], selfReviewNote) {
			start--
		}
		n := slices.IndexFunc(taskNotes, func(re *regexp.Regexp) bool { return re.MatchString(parts[start]) })
		if n < 0 || n >= last {
			break
		}
		end, last = start, n
	}
	task = strings.Join(parts[:end], "\n\n")
	added := parts[end:]

	if first, rest, ok := strings.Cut(task, "\n\n"); ok && resumeNoteRe.MatchString(first) {
		task, added = rest, append([]string{first}, added...)
	}
	for _, re := range taskTemplates {
		if m := re.FindStringSubmatch(task); m != nil {
			task = strings.TrimSpace(m[1] + "\n\n" + task[len(m[0]):])
			added = append([]string{m[2]}, added...)
			break
		}
	}
	return task, strings.TrimSpace(strings.Join(added, "\n\n"))
}

// feedbackCard is the card of a prompt about a PR: comments, merge
// conflicts, both, or failed checks.
func feedbackCard(dir, text string) *phone.Card {
	card := &phone.Card{Kind: phone.CardFeedback, URL: pullURLRe.FindString(text)}
	if strings.HasPrefix(text, checksNote) {
		card.Kind = phone.CardChecks
		for _, m := range failedCheckRe.FindAllStringSubmatch(text, -1) {
			name, err := strconv.Unquote(m[1])
			link, linkErr := strconv.Unquote(m[3])
			if err != nil || linkErr != nil {
				continue
			}
			item := phone.CardItem{Title: name, URL: link}
			if file, ok := strings.CutPrefix(link, checkOutputNote); ok {
				item.URL, item.Where = "", file // merge_command has no page
			}
			card.Items = append(card.Items, item)
		}
		return card
	}

	if m := conflictBaseRe.FindStringSubmatch(text); m != nil {
		card.Base = m[1]
	}
	if file := feedbackFileRe.FindString(text); file != "" {
		card.Items = commentItems(readCardFile(dir, file))
	}
	return card
}

// commentItems reads what renderFeedback wrote. A comment can not start an
// item of its own there (noHeadings).
func commentItems(text string) []phone.CardItem {
	var items []phone.CardItem
	var body []string
	flush := func() {
		if len(items) == 0 {
			return
		}
		it := &items[len(items)-1]
		it.Text = strings.TrimSpace(escapedHeadingRe.ReplaceAllString(strings.Join(body, "\n"), "$1#"))
		// The link to the comment is the last line.
		i := strings.LastIndex(it.Text, "\n")
		if last := it.Text[i+1:]; webLinkRe.MatchString(last) {
			it.Text, it.URL = strings.TrimSpace(it.Text[:i+1]), last
		}
	}

	for line := range strings.SplitSeq(text, "\n") {
		if m := feedbackHeadingRe.FindStringSubmatch(line); m != nil {
			flush()
			items, body = append(items, phone.CardItem{Title: m[1]}), nil
			continue
		}
		body = append(body, line)
	}
	flush()
	return items
}

// reviewItems are the findings of a review as the items of a card.
func reviewItems(rv parsedReview) []phone.CardItem {
	var items []phone.CardItem
	for _, f := range rv.Findings {
		items = append(items, phone.CardItem{Title: f.Title, Severity: f.Severity, Where: f.Where, Text: f.Body})
	}
	return items
}

// noteItems reads your notes from what renderPicks and renderComments wrote:
// the quoted lines, what each is about (an element and its screenshot, or a
// line) and nothing more. The rest is text from the page or the files, in
// code blocks, so nothing in a block counts as a heading or a quote.
func noteItems(text string) []phone.CardItem {
	var items []phone.CardItem
	fence, label := "", ""
	for line := range strings.SplitSeq(text, "\n") {
		if fence != "" {
			if line == fence {
				fence = ""
			} else if len(items) > 0 && slices.Contains([]string{"Source:", "Element (CSS selector):", "Line:"}, label) {
				// The source file comes after the selector, and says more.
				items[len(items)-1].Where = line
				label = ""
			}
			continue
		}

		switch quote, quoted := strings.CutPrefix(line, ">"); {
		case fenceRe.MatchString(line):
			fence = fenceRe.FindString(line)
		case noteHeadingRe.MatchString(line):
			items = append(items, phone.CardItem{Title: strings.TrimPrefix(line, "## ")})
		case quoted && len(items) > 0:
			items[len(items)-1].Text += strings.TrimPrefix(quote, " ") + "\n"
		case len(items) > 0 && pickShotRe.MatchString(line):
			items[len(items)-1].Text += "\n![Screenshot](" + strings.TrimPrefix(line, "Screenshot: ") + ")\n"
		case line != "":
			label = line
		}
	}
	for i := range items {
		items[i].Text = strings.TrimSpace(items[i].Text)
	}
	return items
}

// limitItems keeps a card small: the app asks for the chat every few
// seconds.
func limitItems(card *phone.Card) {
	if n := len(card.Items); n > cardItemsMax {
		card.Items, card.More = slices.Clone(card.Items[:cardItemsMax]), n-cardItemsMax
	}

	left := cardTextMax
	for i := range card.Items {
		it := &card.Items[i]
		limit := min(cardItemMax, left)
		if n := utf8.RuneCountInString(it.Text); n > limit {
			it.Text, it.Truncated = string([]rune(it.Text)[:limit]), true
		}
		left -= utf8.RuneCountInString(it.Text)
	}
}

// readCardFile is the file rel in the worktree dir, or "" when it is gone,
// too big, or not a plain file (reading a pipe would hang all chats).
func readCardFile(dir, rel string) string {
	var data []byte
	err := git.InRoot(dir, func(root *os.Root) error {
		info, err := root.Lstat(rel)
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() || info.Size() > cardFileMax {
			return errors.New("not a file for a card")
		}
		data, err = root.ReadFile(rel)
		return err
	})
	if err != nil {
		return ""
	}
	return strings.ReplaceAll(string(data), "\r\n", "\n")
}
