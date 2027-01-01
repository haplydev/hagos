package phone

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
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

// evilScreen is what a machine that was taken over could send as an
// agent's screen: markup in the text, and CSS, script and paths where
// colors, links and picture names go, and the HTML older apps put on the
// page as it was.
const evilScreen = `{"status":"idle","html":"<img src=x onerror=\"window.pwned=7\">","lines":[
 {"runs":[
  {"t":"<img src=x onerror=\"window.pwned=1\">"},
  {"t":"<b>bold</b>","fg":"red;background:url(/leak)","bg":"#00ff00"},
  {"t":"javascript:window.pwned=2","link":true},
  {"t":"https://ok.dev/x","link":true}
 ],"bar":"#3d0100\" onmouseover=\"window.pwned=5","hang":"5ch;color:red"},
 {"runs":[{"t":"fine","bg":"url(/leak)"}],"shots":["a.png","\"><img src=x onerror=window.pwned=3>.png","../../secret.png"]},
 "<script>window.pwned=4</script>",
 {"runs":"<img src=x onerror=window.pwned=6>"}
]}`

// evilPR is the PR view such a machine could send: markup where numbers
// go, a javascript: link, and script in the body.
const evilPR = `{"number":"<img src=y onerror=window.pwned=11>","title":"<b>t</b>","url":"javascript:window.pwned=12",
 "status":"\"><img src=y onerror=window.pwned=13>","additions":"<img src=y onerror=window.pwned=14>","deletions":1,"changedFiles":2,
 "html":"<p>ok-pr</p><img src=y srcset=/leak onerror=window.pwned=15><a href=\"javascript:window.pwned=16\">l</a><script>window.pwned=17</script><svg onload=window.pwned=18></svg><iframe src=/leak></iframe><video poster=/leak></video>"}`

// screenCheck runs in the page: it opens the agent, checks the screen,
// goes back to the list and opens the agent again, so the screen comes
// from the app's cache, and checks it again. It writes what it saw into
// #test-result.
const screenCheck = `<script>
(async () => {
  const wait = ms => new Promise(r => setTimeout(r, ms));
  const check = () => {
    const s = document.getElementById("screen");
    return {
      pwned: window.pwned ?? null,
      text: s.textContent,
      imgs: [...s.querySelectorAll("img")].map(i => i.getAttribute("src")),
      links: [...s.querySelectorAll("a")].map(a => a.getAttribute("href")),
      scripts: s.querySelectorAll("script").length,
      handlers: [...s.querySelectorAll("*")].flatMap(e => [...e.attributes].map(a => a.name)).filter(n => n.startsWith("on")),
      styles: [...s.querySelectorAll("[style]")].map(e => e.getAttribute("style")),
    };
  };
  const out = {};
  try {
    location.hash = "#a/" + encodeURIComponent("w1:p1@vm-1");
    for (let i = 0; i < 200 && !document.getElementById("screen")?.textContent.includes("fine"); i++) await wait(50);
    await wait(300);
    out.first = check();
    location.hash = "";
    await wait(300);
    const back = new Promise(r => addEventListener("hashchange", r, { once: true }));
    location.hash = "#a/" + encodeURIComponent("w1:p1@vm-1");
    await back;
    out.cached = check();
    // The agent's links in the header, and its PR view.
    out.header = [...document.querySelectorAll("#aLink a")].map(a => a.getAttribute("href"));
    location.hash = "#a/" + encodeURIComponent("w1:p1@vm-1") + "/pr";
    for (let i = 0; i < 200 && !document.getElementById("prText")?.textContent.includes("ok-pr"); i++) await wait(50);
    const v = document.getElementById("prView");
    out.pr = {
      pwned: window.pwned ?? null,
      text: v.textContent,
      links: [...v.querySelectorAll("[href]")].map(a => a.getAttribute("href")),
      unsafe: v.querySelectorAll("#prText :is(iframe, svg, [srcset], [poster])").length,
      scripts: v.querySelectorAll("script").length,
      handlers: [...v.querySelectorAll("*")].flatMap(e => [...e.attributes].map(a => a.name)).filter(n => n.startsWith("on")),
    };
  } catch (e) {
    out.error = String(e);
  }
  const pre = document.createElement("pre");
  pre.id = "test-result";
  pre.textContent = JSON.stringify(out);
  document.body.append(pre);
})();
</script>`

// TestScreenMarkupStaysInert opens the real phone app in headless Chrome
// with an agent whose machine sends markup and script as its screen, and
// checks none of it runs or becomes elements: first from the network, then
// from the app's cache of the screen. It is skipped without Chrome, except
// in CI.
func TestScreenMarkupStaysInert(t *testing.T) {
	if testing.Short() {
		t.Skip("starts Chrome")
	}
	bin := findChrome()
	if bin == "" {
		// GitHub's runners have Chrome: in CI a missing one is a failure,
		// not a test that quietly never runs.
		if os.Getenv("CI") != "" {
			t.Fatal("no Chrome or Chromium on this CI runner")
		}
		t.Skip("no Chrome or Chromium on this machine")
	}
	page, err := os.ReadFile("../../phone/index.html")
	if err != nil {
		t.Fatal(err)
	}
	app := strings.Replace(string(page), "</body>", screenCheck+"\n</body>", 1)

	var mu sync.Mutex
	var asked []string
	screens := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked = append(asked, r.URL.Path)
		mu.Unlock()
		switch {
		case r.URL.Path == "/":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, app)
		case r.URL.Path == "/api/state":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"agents":[{"pane":"w1:p1@vm-1","name":"eng-1","repo":"me/app","status":"idle","machine":"vm-1","pr":true,"prNumber":5,"url":"javascript:window.pwned=18"}],"repos":[],"repoDirs":[],"kinds":[],"choices":{},"jobs":[],"loops":[],"pages":[],"machines":[]}`)
		case strings.HasSuffix(r.URL.Path, "/screen"):
			mu.Lock()
			screens++
			n := screens
			mu.Unlock()
			if n > 1 {
				// Only the first read works, so the second look at the
				// agent shows what the app kept.
				http.Error(w, "busy", http.StatusServiceUnavailable)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, evilScreen)
		case strings.HasSuffix(r.URL.Path, "/pr"):
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, evilPR)
		case strings.Contains(r.URL.Path, "/upload/"):
			w.Header().Set("Content-Type", "image/png")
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
	type seen struct {
		Pwned    any      `json:"pwned"`
		Text     string   `json:"text"`
		Imgs     []string `json:"imgs"`
		Links    []string `json:"links"`
		Scripts  int      `json:"scripts"`
		Unsafe   int      `json:"unsafe"`
		Handlers []string `json:"handlers"`
		Styles   []string `json:"styles"`
	}
	var res struct {
		First, Cached *seen
		Header        []string
		PR            *seen
		Error         string
	}
	if err := json.Unmarshal([]byte(html.UnescapeString(string(m[1]))), &res); err != nil {
		t.Fatalf("%v: %s", err, m[1])
	}
	if res.Error != "" || res.First == nil || res.Cached == nil || res.PR == nil {
		t.Fatalf("the check in the page failed: %+v", res)
	}
	for name, s := range map[string]*seen{"from the machine": res.First, "from the cache": res.Cached} {
		if s.Pwned != nil {
			t.Errorf("%s: a script ran (pwned = %v)", name, s.Pwned)
		}
		if !strings.Contains(s.Text, `<img src=x onerror="window.pwned=1">`) || !strings.Contains(s.Text, "<b>bold</b>") || !strings.Contains(s.Text, "fine") {
			t.Errorf("%s: the markup is not shown as text: %q", name, s.Text)
		}
		if want := "api/agents/w1%3Ap1%40vm-1/upload/a.png"; len(s.Imgs) != 1 || s.Imgs[0] != want {
			t.Errorf("%s: pictures = %q, want only %q", name, s.Imgs, want)
		}
		if len(s.Links) != 1 || s.Links[0] != "https://ok.dev/x" {
			t.Errorf("%s: links = %q, want only https://ok.dev/x", name, s.Links)
		}
		if s.Scripts != 0 || len(s.Handlers) != 0 {
			t.Errorf("%s: %d scripts, handlers %q", name, s.Scripts, s.Handlers)
		}
		for _, st := range s.Styles {
			if strings.Contains(st, "url(") || strings.Contains(st, "red") || strings.Contains(st, "onmouseover") {
				t.Errorf("%s: a style from the machine got in: %q", name, st)
			}
		}
	}
	if want := []string{"#a/w1%3Ap1%40vm-1/diff", "#a/w1%3Ap1%40vm-1/pr"}; !slices.Equal(res.Header, want) {
		t.Errorf("header links = %q, want %q (no javascript: app link)", res.Header, want)
	}
	if res.PR.Pwned != nil || res.PR.Scripts != 0 || res.PR.Unsafe != 0 || len(res.PR.Handlers) != 0 {
		t.Errorf("PR view: pwned = %v, %d scripts, %d unsafe elements, handlers %q", res.PR.Pwned, res.PR.Scripts, res.PR.Unsafe, res.PR.Handlers)
	}
	if !strings.Contains(res.PR.Text, "ok-pr") || !strings.Contains(res.PR.Text, "<b>t</b>") {
		t.Errorf("PR view text: %q", res.PR.Text)
	}
	for _, l := range res.PR.Links {
		if strings.HasPrefix(strings.ToLower(l), "javascript:") {
			t.Errorf("PR view has a javascript: link: %q", l)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	for _, p := range asked {
		if p == "/x" || p == "/leak" || strings.Contains(p, "secret") {
			t.Errorf("the page asked for %s, which only the machine's markup names", p)
		}
	}
	if screens < 1 {
		t.Errorf("the page never asked for the screen; asked %q", asked)
	}
}

// findChrome is a Chrome or Chromium on this machine, or "".
func findChrome() string {
	// As for make phone-shots, allow an explicit binary. On macOS,
	// chrome-headless-shell can test widths below desktop Chrome's minimum.
	if bin := os.Getenv("CHROME"); bin != "" {
		return bin
	}
	for _, p := range []string{
		"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
		"/Applications/Chromium.app/Contents/MacOS/Chromium",
	} {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	for _, name := range []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser", "chrome-headless-shell"} {
		if p, err := exec.LookPath(name); err == nil {
			return p
		}
	}
	return ""
}
