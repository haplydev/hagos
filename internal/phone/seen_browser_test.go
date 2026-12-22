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
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// seenCheck runs in the page. It tells the fake hub each step, then: shows
// the agents list, opens agent A under its PR page, watches agent B until
// it is done, and opens agent C twice (the second time from the cache,
// while the hub fails every read).
const seenCheck = `<script>
(async () => {
  const wait = ms => new Promise(r => setTimeout(r, ms));
  const step = s => fetch("/test/step/" + s, { cache: "no-store" });
  const out = {};
  try {
    await step("list");
    for (let i = 0; i < 100 && !document.body.textContent.includes("eng-a"); i++) await wait(50);
    await wait(3000);
    await step("under");
    location.hash = "#a/" + encodeURIComponent("w1:p1") + "/pr";
    await wait(6000);
    await step("watch");
    location.hash = "#a/" + encodeURIComponent("w2:p1");
    for (let i = 0; i < 400 && !document.getElementById("screen")?.textContent.includes("B is done"); i++) await wait(50);
    await wait(6000);
    await step("first");
    location.hash = "#a/" + encodeURIComponent("w3:p1");
    for (let i = 0; i < 200 && !document.getElementById("screen")?.textContent.includes("C is done"); i++) await wait(50);
    await wait(1000);
    await step("cached");
    location.hash = "";
    await wait(300);
    location.hash = "#a/" + encodeURIComponent("w3:p1");
    await wait(6000);
    out.cached = document.getElementById("screen")?.textContent ?? "";
    await step("end");
  } catch (e) {
    out.error = String(e);
  }
  const pre = document.createElement("pre");
  pre.id = "test-result";
  pre.textContent = JSON.stringify(out);
  document.body.append(pre);
})();
</script>`

// TestPhoneSeen opens the real phone app in headless Chrome against a fake
// hub, and checks which replies it says it showed (POST seen): not from
// the agents list, not under another page, the reply of an agent that
// finishes while you watch (once), and not from the cache or after a
// failed load. It is skipped without Chrome, except in CI.
func TestPhoneSeen(t *testing.T) {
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
	app := strings.Replace(string(page), "</body>", seenCheck+"\n</body>", 1)

	var mu sync.Mutex
	step := ""
	var seen []string // "step pane body"
	reads := map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		pane := strings.TrimPrefix(r.URL.Path, "/api/agents/")
		pane, _, _ = strings.Cut(pane, "/")
		switch {
		case r.URL.Path == "/":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, app)
		case strings.HasPrefix(r.URL.Path, "/test/step/"):
			step = strings.TrimPrefix(r.URL.Path, "/test/step/")
		case r.URL.Path == "/api/state":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"agents":[
				{"pane":"w1:p1","name":"eng-a","repo":"me/app","status":"done","pr":true,"prNumber":5},
				{"pane":"w2:p1","name":"eng-b","repo":"me/app","status":"working"},
				{"pane":"w3:p1","name":"eng-c","repo":"me/app","status":"done"}],
				"repos":[],"repoDirs":[],"kinds":[],"choices":{},"jobs":[],"loops":[],"pages":[],"machines":[]}`)
		case strings.HasSuffix(r.URL.Path, "/screen"):
			reads[pane]++
			w.Header().Set("Content-Type", "application/json")
			switch {
			case pane == "w1:p1":
				fmt.Fprint(w, `{"status":"done","reply":"term_a:1","lines":[{"runs":[{"t":"A is done"}]}]}`)
			case pane == "w2:p1" && reads[pane] <= 2:
				fmt.Fprint(w, `{"status":"working","lines":[{"runs":[{"t":"B works"}]}]}`)
			case pane == "w2:p1":
				fmt.Fprint(w, `{"status":"done","reply":"term_b:5","lines":[{"runs":[{"t":"B is done"}]}]}`)
			case pane == "w3:p1" && step == "first":
				fmt.Fprint(w, `{"status":"done","reply":"term_c:2","lines":[{"runs":[{"t":"C is done"}]}]}`)
			default:
				http.Error(w, "busy", http.StatusServiceUnavailable)
			}
		case strings.HasSuffix(r.URL.Path, "/seen") && r.Method == http.MethodPost:
			body, _ := io.ReadAll(r.Body)
			seen = append(seen, step+" "+pane+" "+string(body))
			if pane == "w3:p1" {
				// It could not be kept: the app tries again with the next
				// fresh load, and only then.
				http.Error(w, "disk full", http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		case strings.HasSuffix(r.URL.Path, "/pr"):
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"number":5,"title":"t","url":"https://github.com/me/app/pull/5","status":"open","html":"<p>pr</p>"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin, "--headless=new", "--disable-gpu", "--no-first-run",
		"--no-default-browser-check", "--user-data-dir="+t.TempDir(), "--window-size=500,844",
		"--virtual-time-budget=60000", "--dump-dom", srv.URL+"/").Output()
	if err != nil {
		t.Fatalf("chrome: %v", err)
	}
	m := regexp.MustCompile(`(?s)<pre id="test-result">(.*?)</pre>`).FindSubmatch(out)
	if m == nil {
		t.Fatalf("the page wrote no result:\n%s", out)
	}
	var res struct {
		Cached string
		Error  string
	}
	if err := json.Unmarshal([]byte(html.UnescapeString(string(m[1]))), &res); err != nil {
		t.Fatalf("%v: %s", err, m[1])
	}
	mu.Lock()
	defer mu.Unlock()
	if res.Error != "" || step != "end" {
		t.Fatalf("the check in the page failed at %q: %+v", step, res)
	}
	if !strings.Contains(res.Cached, "C is done") {
		t.Errorf("the second look at C does not show the cached screen: %q", res.Cached)
	}
	if reads["w1:p1"] < 2 || reads["w3:p1"] < 3 {
		t.Errorf("screen reads %v: A under the PR page and C from the cache should still poll", reads)
	}
	want := []string{
		`watch w2:p1 {"reply":"term_b:5"}`,
		`first w3:p1 {"reply":"term_c:2"}`,
	}
	if !slices.Equal(seen, want) {
		t.Errorf("seen posts\n%s\nwant\n%s", strings.Join(seen, "\n"), strings.Join(want, "\n"))
	}
}
