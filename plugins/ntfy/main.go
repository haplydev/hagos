// Command agentctl-ntfy is the agentctl plugin for ntfy (https://ntfy.sh):
// agentctl's notifications also go to an ntfy topic, so they reach your
// phone. It is small on purpose, as an example to copy: describe, doctor
// and event, as docs/plugins-plan.md says. It does not import agentctl.
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const usage = `agentctl-ntfy: the agentctl plugin for ntfy

  agentctl-ntfy doctor     check the config
  agentctl-ntfy event      send an agentctl event on stdin to ntfy (the watch service runs it)
  agentctl-ntfy describe   what this plugin can do

Turn it on in ~/.config/agentctl/config.toml:

  [plugins.ntfy]
  topic_url = "https://ntfy.sh/<topic>"
  only_when_away = true   # default: from a Mac only when nobody has used it for 10 minutes
`

// config is [plugins.ntfy], which agentctl gives as JSON.
type config struct {
	TopicURL     string `json:"topic_url"`
	OnlyWhenAway *bool  `json:"only_when_away"` // default true
}

func (c config) onlyWhenAway() bool { return c.OnlyWhenAway == nil || *c.OnlyWhenAway }

func loadConfig() (config, error) {
	var c config
	if s := os.Getenv("AGENTCTL_PLUGIN_CONFIG"); s != "" {
		if err := json.Unmarshal([]byte(s), &c); err != nil {
			return c, fmt.Errorf("the [plugins.ntfy] config: %w", err)
		}
	}
	return c, nil
}

func main() {
	if err := run(os.Args[1:], os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string, stdin io.Reader, stdout io.Writer) error {
	if len(args) == 0 {
		fmt.Fprint(stdout, usage)
		return nil
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	enc := json.NewEncoder(stdout)
	switch args[0] {
	case "describe":
		return enc.Encode(map[string]any{"hooks": []string{"event", "doctor"}, "events": []string{"notify"}})
	case "event":
		return handleEvent(cfg, stdin)
	case "doctor":
		return enc.Encode(doctor(cfg))
	case "help", "-h", "--help":
		fmt.Fprint(stdout, usage)
		return nil
	}
	return fmt.Errorf("unknown command %q\n\n%s", args[0], usage)
}

// event is what agentctl's event hook sends on stdin (the fields we use).
type event struct {
	Type  string    `json:"type"`
	At    time.Time `json:"at"`
	Title string    `json:"title"`
	Body  string    `json:"body"`
}

// maxAge is how old a notification may be and still go out. agentctl tries
// a failed event again for a day; "eng-1 is done" from this morning is no
// news.
const maxAge = 15 * time.Minute

// handleEvent posts a notify event to the topic, ntfy style: the body is
// the message, the title a header. An error makes agentctl try again later,
// so it only returns one when trying again can help. What it skips, it
// says on stderr, which goes to the watch log.
func handleEvent(cfg config, r io.Reader) error {
	var ev event
	if err := json.NewDecoder(r).Decode(&ev); err != nil {
		return fmt.Errorf("reading the event: %w", err)
	}
	if ev.Type != "notify" {
		return nil
	}
	if cfg.TopicURL == "" {
		fmt.Fprintln(os.Stderr, "no topic_url in [plugins.ntfy]: not sent")
		return nil // trying again would not help; doctor says what to set
	}
	if !ev.At.IsZero() && time.Since(ev.At) > maxAge {
		fmt.Fprintf(os.Stderr, "not sent: %q is from %s\n", ev.Title, ev.At.Local().Format("Jan 2 15:04"))
		return nil
	}
	if cfg.onlyWhenAway() && !away() {
		return nil // the Mac you sit at shows it already
	}
	req, err := http.NewRequest("POST", cfg.TopicURL, strings.NewReader(ev.Body))
	if err != nil {
		return err
	}
	req.Header.Set("Title", ev.Title)
	req.Header.Set("Tags", "robot")
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 == 2 {
		return nil
	}
	msg, _ := io.ReadAll(io.LimitReader(resp.Body, 200))
	err = fmt.Errorf("ntfy answered %s: %s", resp.Status, strings.TrimSpace(string(msg)))
	if resp.StatusCode/100 == 4 && resp.StatusCode != http.StatusTooManyRequests {
		fmt.Fprintf(os.Stderr, "not sent: %v\n", err) // the same request fails again
		return nil
	}
	return err
}

// away tells whether nobody has used this Mac for 10 minutes. Elsewhere
// (a Linux hub) nobody sits at it, so it is always true. A variable for
// tests.
var away = func() bool {
	if runtime.GOOS != "darwin" {
		return true
	}
	out, err := exec.Command("ioreg", "-c", "IOHIDSystem", "-d", "4").Output()
	if err != nil {
		return false
	}
	for line := range strings.SplitSeq(string(out), "\n") {
		if !strings.Contains(line, `"HIDIdleTime"`) {
			continue
		}
		_, v, _ := strings.Cut(line, "=")
		ns, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		return err == nil && time.Duration(ns) > 10*time.Minute
	}
	return false
}

// doctorLine is one line of `doctor`, as agentctl doctor reads it.
type doctorLine struct {
	OK   bool   `json:"ok"`
	Text string `json:"text"`
	Fix  string `json:"fix,omitempty"`
}

// doctor checks the config. It sends nothing: that would buzz the phone.
func doctor(cfg config) doctorLine {
	fix := `set topic_url = "https://ntfy.sh/<topic>" in [plugins.ntfy]`
	if cfg.TopicURL == "" {
		return doctorLine{Text: "no topic_url", Fix: fix}
	}
	u, err := url.Parse(cfg.TopicURL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || strings.Trim(u.Path, "/") == "" {
		return doctorLine{Text: fmt.Sprintf("topic_url %q is not a URL to a topic", cfg.TopicURL), Fix: fix}
	}
	when := "always"
	if cfg.onlyWhenAway() && runtime.GOOS == "darwin" {
		when = "when nobody has used this Mac for 10 minutes"
	}
	return doctorLine{OK: true, Text: "sends notifications to " + u.Host + ", " + when}
}
