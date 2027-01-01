package phone

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// draftsCheck runs in the page: it waits for the drafts, puts one in the
// box (what was there is saved first), saves a change with Save draft,
// puts it in the box again and starts it. It writes what it saw into
// #test-result.
const draftsCheck = `<script>
(async () => {
  const wait = ms => new Promise(r => setTimeout(r, ms));
  const $ = s => document.querySelector(s);
  const out = {};
  try {
    for (let i = 0; i < 200 && !document.querySelector("[data-draft]"); i++) await wait(50);
    const box = $("#drafts");
    $(".composeShortcut").click();
    await wait(0);
    out.list = {
      pwned: window.pwned ?? null,
      text: box.textContent,
      imgs: box.querySelectorAll("img").length,
      rows: [...box.querySelectorAll("[data-draft]")].map(r => r.dataset.draft),
      shown: !$("#draftsWrap").hidden,
      saveDisabled: $("#saveDraft").disabled,
    };
    const task = $("#task");
    task.value = "what I was typing";
    task.dispatchEvent(new Event("input", { bubbles: true }));
    await wait(0);
    out.saveEnabled = !$("#saveDraft").disabled;
    out.saveLabel = $("#saveDraft").innerText.trim();
    $("#composeSheet > header > button:first-of-type").click();
    await wait(0);
    box.querySelector('[data-draft="1"]').click();
    for (let i = 0; i < 100 && $("#task")?.value !== "plain idea"; i++) await wait(50);
    out.loaded = { task: $("#task").value, repo: $("#repo").value, on: !!box.querySelector('.draft.on [data-draft="1"]') };
    const loadedTask = $("#task");
    loadedTask.value = "plain idea, better";
    loadedTask.dispatchEvent(new Event("input", { bubbles: true }));
    await wait(0);
    $("#saveDraft").click();
    for (let i = 0; i < 100 && $("#composeSheet"); i++) await wait(50);
    out.saved = { task: localStorage.getItem("task") || "" };
    box.querySelector('[data-draft="1"]').click();
    for (let i = 0; i < 100 && $("#task")?.value !== "plain idea"; i++) await wait(50);
    $("#new").requestSubmit();
    for (let i = 0; i < 100 && $("#composeSheet"); i++) await wait(50);
    out.started = { task: localStorage.getItem("task") || "", on: !!box.querySelector(".on") };
  } catch (e) {
    out.error = String(e);
  }
  const pre = document.createElement("pre");
  pre.id = "test-result";
  pre.textContent = JSON.stringify(out);
  document.body.append(pre);
})();
</script>`

// TestDraftsInThePage opens the real phone app in headless Chrome with two
// drafts, one with markup in its text. It is skipped without Chrome, except
// in CI.
func TestDraftsInThePage(t *testing.T) {
	t.Run("update", func(t *testing.T) { runDraftsPage(t, false) })
	t.Run("removed elsewhere", func(t *testing.T) { runDraftsPage(t, true) })
}

func runDraftsPage(t *testing.T, missing bool) {
	if testing.Short() {
		t.Skip("starts Chrome")
	}
	bin := findChrome()
	if bin == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("no Chrome or Chromium on this CI runner")
		}
		t.Skip("no Chrome or Chromium on this machine")
	}
	page, err := os.ReadFile("../../phone/index.html")
	if err != nil {
		t.Fatal(err)
	}
	app := strings.Replace(string(page), "</body>", draftsCheck+"\n</body>", 1)

	var mu sync.Mutex
	posts := map[string][]map[string]any{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			data, _ := io.ReadAll(r.Body)
			var body map[string]any
			_ = json.Unmarshal(data, &body)
			mu.Lock()
			posts[r.URL.Path] = append(posts[r.URL.Path], body)
			mu.Unlock()
			if missing && r.URL.Path == "/api/drafts/1" {
				http.Error(w, "draft removed", http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"id":"j1","message":"ok"}`)
			return
		}
		switch r.URL.Path {
		case "/":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, app)
		case "/api/state":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"agents":[],"repos":["me/app"],"repoDirs":[],"kinds":["claude-code"],"choices":{},"jobs":[],"loops":[],"pages":[],"machines":[],
				"drafts":[{"id":2,"text":"<img src=x onerror=\"window.pwned=1\"> evil","created":"2026-12-13T10:00:00Z","updated":"2026-12-13T10:00:00Z"},
				{"id":1,"text":"plain idea","repo":"me/app","created":"2026-12-12T10:00:00Z","updated":"2026-12-12T10:00:00Z"}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	out, err := dumpPage(exec.CommandContext(ctx, bin, "--headless=new", "--disable-gpu", "--no-first-run",
		"--no-default-browser-check", "--user-data-dir="+t.TempDir(), "--window-size=500,844",
		"--virtual-time-budget=20000", "--dump-dom", srv.URL+"/"))
	if err != nil {
		t.Fatalf("chrome: %v", err)
	}
	m := regexp.MustCompile(`(?s)<pre id="test-result">(.*?)</pre>`).FindSubmatch(out)
	if m == nil {
		t.Fatalf("the page wrote no result:\n%s", out)
	}
	var res struct {
		List struct {
			Pwned        any      `json:"pwned"`
			Text         string   `json:"text"`
			Imgs         int      `json:"imgs"`
			Rows         []string `json:"rows"`
			Shown        bool     `json:"shown"`
			SaveDisabled bool     `json:"saveDisabled"`
		} `json:"list"`
		SaveEnabled bool   `json:"saveEnabled"`
		SaveLabel   string `json:"saveLabel"`
		Loaded      struct {
			Task, Repo string
			On         bool
		} `json:"loaded"`
		Saved   struct{ Task string } `json:"saved"`
		Started struct {
			Task string
			On   bool
		} `json:"started"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal([]byte(html.UnescapeString(string(m[1]))), &res); err != nil {
		t.Fatalf("%v: %s", err, m[1])
	}
	if res.Error != "" {
		t.Fatalf("the check in the page failed: %s", res.Error)
	}
	l := res.List
	if l.Pwned != nil || l.Imgs != 0 || !strings.Contains(l.Text, `<img src=x onerror="window.pwned=1"> evil`) {
		t.Errorf("a draft's markup got in: %+v", l)
	}
	if !l.Shown || strings.Join(l.Rows, ",") != "2,1" || !strings.Contains(l.Text, "me/app") {
		t.Errorf("list = %+v", l)
	}
	if res.SaveLabel != "Save draft" || !l.SaveDisabled || !res.SaveEnabled {
		t.Errorf("draft button label %q, disabled when empty %v, enabled with text %v", res.SaveLabel, l.SaveDisabled, res.SaveEnabled)
	}
	if res.Loaded.Task != "plain idea" || res.Loaded.Repo != "me/app" || !res.Loaded.On {
		t.Errorf("loaded = %+v", res.Loaded)
	}
	if res.Saved.Task != "" || res.Started.Task != "" || res.Started.On {
		t.Errorf("saved = %+v, started = %+v", res.Saved, res.Started)
	}

	mu.Lock()
	defer mu.Unlock()
	// What was in the box became a new draft, with no repo. A replacement
	// for a draft removed on another device keeps its original repo.
	created := posts["/api/drafts"]
	if missing {
		if len(created) != 2 || created[1]["text"] != "plain idea, better" || created[1]["repo"] != "me/app" {
			t.Errorf("replacement draft: %v", created)
		}
	} else if len(created) != 1 {
		t.Errorf("unexpected new drafts: %v", created)
	}
	if len(created) == 0 || created[0]["text"] != "what I was typing" || created[0]["repo"] != nil {
		t.Errorf("new drafts: %v", created)
	}
	// The change went to the draft that was in the box, with its repo.
	if p := posts["/api/drafts/1"]; len(p) != 1 || p[0]["text"] != "plain idea, better" || p[0]["repo"] != "me/app" {
		t.Errorf("changed drafts: %v", p)
	}
	if p := posts["/api/start"]; len(p) != 1 || p[0]["text"] != "plain idea" || p[0]["draft"] != float64(1) || p[0]["repo"] != "me/app" {
		t.Errorf("starts: %v", p)
	}
}
