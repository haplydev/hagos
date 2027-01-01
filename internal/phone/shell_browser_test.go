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
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

// shellStub stands in for the iOS app's bridge (ios/Hagos/Bridge.swift)
// before the page starts: window.webkit.messageHandlers.hagos. It keeps
// what the page sent and answers hello as BRIDGE says. It also counts the
// page's reads.
const shellStub = `<script>
window.__sent = [];
window.__reads = [];
// The web view can still be sizing itself when the first layout runs.
if (BRIDGE === "launch") Object.defineProperty(visualViewport, "height", {configurable: true, value: 0});
const origFetch = window.fetch;
window.fetch = (url, opts) => { window.__reads.push(String(url)); return origFetch(url, opts); };
window.webkit = { messageHandlers: { hagos: { postMessage(m) {
  window.__sent.push(m);
  if (BRIDGE === "none") return new Promise(() => {});
  if (BRIDGE === "reject") return Promise.reject(new Error("unknown message"));
  if (BRIDGE === "limited") return Promise.resolve({ version: 1, features: [], hub: { name: "old" } });
  if (m.type === "hello" && BRIDGE === "launch") {
    window.__mounted = !!document.querySelector("#home");
    // Native came to the foreground after answering hello but before
    // WebKit delivered that answer to the page.
    dispatchEvent(new CustomEvent("hagos-shell", {detail: {visible: true}}));
    return Promise.resolve({version: 1, features: ["switcher", "visibility"], visible: false, hub: {name: "work"}});
  }
  if (m.type === "hello" && BRIDGE === "late") {
    return new Promise(resolve => setTimeout(() => resolve({version: 1, features: ["switcher", "visibility"], visible: true, hub: {name: "work"}}), 3200));
  }
  if (m.type === "hello") return Promise.resolve({ version: 1, features: ["switcher", "visibility", "haptic", "later"], visible: true, hub: { name: "work <b>mac</b>" } });
  return Promise.resolve(null);
} } } };
</script>`

// shellCheck runs in the page after it starts: it opens an agent, hides
// the page through the bridge, waits, and shows it again, counting the
// reads of the state and the screen.
const shellCheck = `<script>
(async () => {
  const wait = ms => new Promise(r => setTimeout(r, ms));
  const $ = s => document.querySelector(s);
  const choice = "[data-dmk-modal][data-open]:not(.sheet)";
  const polls = () => window.__reads.filter(u => u.includes("api/state") || u.endsWith("/screen")).length;
  const shellEvent = detail => dispatchEvent(new CustomEvent("hagos-shell", { detail }));
  const out = {};
  try {
    for (let i = 0; i < 100 && !document.querySelector("#agents a"); i++) await wait(50);
    out.agents = document.querySelectorAll("#agents a").length;
    // Past the 3 seconds the page waits for an answer to hello.
    await wait(3500);
    out.mounted = window.__mounted;
    out.height = $("#home").offsetHeight;
    out.hubs = { hidden: !$("#hubs")?.offsetHeight, text: $("#hubs")?.textContent ?? "", html: $("#hubs")?.innerHTML ?? "" };
    out.layout = {
      app: document.documentElement.classList.contains("app"),
      header: $("#home > header").offsetHeight,
      dock: $("#dock")?.offsetHeight > 0,
      connInDock: !!$("#dock #conn"),
    };
    // A long name while offline: the name gives way, the bar stays on screen.
    const hubName = $("#hubName") ?? {};
    const name = hubName.textContent;
    hubName.textContent = "a very long hub name for the work mac in the office ".repeat(3);
    $("#conn").textContent = "No access";
    $("#conn").classList.add("show");
    // Each item, not the bar: with its max-width the bar fits even when they spill out.
    out.layout.fits = [...($("#dock")?.children ?? [])].every(el => {
      const b = el.getBoundingClientRect();
      return b.left >= 0 && b.right <= innerWidth;
    });
    $("#conn").classList.remove("show");
    hubName.textContent = name;
    (out.layout.dock ? $("#dockMore") : $('#home header [aria-label="More"]')).click();
    await wait(0);
    out.version = $(choice+" .about")?.textContent;
    out.more = [...document.querySelectorAll(choice+" section button")].map(b => b.textContent);
    $(choice+" > header button").click();
    await wait(0);
    if (BRIDGE === "ok") {
      // A Switch ticks once, through the app. Without the app's handler,
      // Safari would tick too, for the input's switch attribute.
      $(".composeShortcut").click();
      await wait(50);
      $("#tuneBtn").click();
      await wait(50);
      const before = window.__sent.length;
      $("#ship").click();
      await wait(50);
      out.switchTicks = window.__sent.slice(before).map(m => m.type + " " + m.kind);
      out.webTick = !!document.querySelector("input[switch]");
      $("#composeSheet > header > button:first-of-type").click();
      await wait(50);
    }
    $("#hubs")?.click();
    location.hash = "#a/" + encodeURIComponent("w1:p1");
    await wait(3000);
    out.shownPolls = polls();
    shellEvent({ visible: false });
    await wait(50);
    const before = polls();
    await wait(15000);
    out.hiddenPolls = polls() - before;
    shellEvent({ visible: true });
    await wait(100);
    out.resumePolls = polls() - before;
    // Safari and the Home Screen app: the page itself goes hidden and back.
    let vis = "visible";
    Object.defineProperty(document, "visibilityState", { configurable: true, get: () => vis });
    vis = "hidden";
    document.dispatchEvent(new Event("visibilitychange"));
    await wait(50);
    const docBefore = polls();
    await wait(15000);
    out.docHiddenPolls = polls() - docBefore;
    vis = "visible";
    document.dispatchEvent(new Event("visibilitychange"));
    await wait(100);
    out.docResumePolls = polls() - docBefore;
    await wait(6000);
    out.docLaterPolls = polls() - docBefore;
    if (BRIDGE === "ok") {
      // A keyboard shrinks the visual viewport and can pan it down. In the app
      // iOS moves the page, so the page keeps its place and size. It ignores
      // edge drags until the keyboard closes.
      const page = $("#agentView");
      ` + edgeDrag + `
      const v = window.visualViewport;
      Object.defineProperties(v, {
        height: {configurable: true, value: innerHeight - 200},
        offsetTop: {configurable: true, value: 20}
      });
      v.dispatchEvent(new Event("resize"));
      await wait(30);
      const bounds = page.getBoundingClientRect();
      out.staysWithKeyboard = bounds.top === 0 && bounds.height === innerHeight && !drag(page, "pointercancel");
      delete v.height;
      delete v.offsetTop;
      v.dispatchEvent(new Event("resize"));
      await wait(30);
      out.canSwipe = page.getBoundingClientRect().height === v.height && drag(page, "pointercancel");
    }
    out.sent = window.__sent.map(m => m.type);
    out.hello = window.__sent.find(m => m.type === "hello") || null;
    out.sw = window.__reads.some(u => u.includes("api/push"));
  } catch (e) {
    out.error = String(e);
  }
  const pre = document.createElement("pre");
  pre.id = "test-result";
  pre.textContent = JSON.stringify(out);
  document.body.append(pre);
})();
</script>`

type shellSeen struct {
	Agents  int
	Mounted bool
	Height  int
	Hubs    struct {
		Hidden     bool
		Text, HTML string
	}
	Layout struct {
		App        bool
		Header     int
		Dock       bool
		ConnInDock bool
		Fits       bool
	}
	Version                              string
	More                                 []string
	ShownPolls, HiddenPolls, ResumePolls int
	DocHiddenPolls, DocResumePolls       int
	DocLaterPolls                        int
	StaysWithKeyboard, CanSwipe          bool
	SwitchTicks                          []string
	WebTick                              bool
	Sent                                 []string
	Hello                                *struct {
		Version  int
		Features []string
	}
	SW    bool
	Error string
}

// runShellPage opens the phone app in headless Chrome with the bridge stub
// answering as bridge says, and returns what shellCheck saw.
func runShellPage(t *testing.T, bridge string) shellSeen {
	t.Helper()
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
	stub := strings.Replace(shellStub, "<script>", "<script>const BRIDGE = "+fmt.Sprintf("%q", bridge)+";", 1)
	app := strings.Replace(string(page), "<head>", "<head>"+stub, 1)
	app = strings.Replace(app, "</body>", shellCheck+"\n</body>", 1)
	files := fstest.MapFS{"index.html": {Data: []byte(app)}}
	web := New(Deps{StaticFS: files, Version: "20261215.0651-v12.34.56"}).Mux()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/":
			web.ServeHTTP(w, r)
		case r.URL.Path == "/api/state":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"agents":[{"pane":"w1:p1","name":"eng-1","repo":"me/app","status":"idle"}],"repos":[],"repoDirs":[],"kinds":[],"choices":{},"jobs":[],"loops":[],"pages":[{"title":"Digest","href":"p/digest/","plugin":"digest"},{"title":"Away","href":"https://example.com/","plugin":"bad"}],"machines":[]}`)
		case strings.HasSuffix(r.URL.Path, "/screen"):
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"status":"idle","lines":[{"runs":[{"t":"hello"}]}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	out, err := dumpPage(exec.CommandContext(ctx, bin, "--headless=new", "--disable-gpu", "--no-first-run",
		"--no-default-browser-check", "--user-data-dir="+t.TempDir(),
		// The phone's layout. TestWideApp has the iPad's.
		"--window-size=500,844",
		// With virtual time, a page slide never ends and leaves the page off screen.
		"--virtual-time-budget=70000", "--force-prefers-reduced-motion", "--dump-dom", srv.URL+"/"))
	if err != nil {
		t.Fatalf("chrome: %v", err)
	}
	m := regexp.MustCompile(`(?s)<pre id="test-result">(.*?)</pre>`).FindSubmatch(out)
	if m == nil {
		t.Fatalf("the page wrote no result:\n%s", out)
	}
	var res shellSeen
	if err := json.Unmarshal([]byte(html.UnescapeString(string(m[1]))), &res); err != nil {
		t.Fatalf("%v: %s", err, m[1])
	}
	if res.Error != "" {
		t.Fatalf("the check in the page failed: %s", res.Error)
	}
	if res.Version != "Hagos Web 20261215.0651-v12.34.56" {
		t.Errorf("More shows %q, want the version of the page served by the hub", res.Version)
	}
	return res
}

// checkPageVisibility: when the page itself is hidden (the phone locked,
// another app in front), it reads nothing, and when it is shown again it
// reads once at once and goes on polling. With or without the iOS app.
func checkPageVisibility(t *testing.T, res shellSeen) {
	t.Helper()
	if res.DocHiddenPolls != 0 {
		t.Errorf("%d reads while the page was hidden, want none", res.DocHiddenPolls)
	}
	if res.DocResumePolls < 1 || res.DocResumePolls > 3 {
		t.Errorf("%d reads just after the page was shown again, want the state and the screen once", res.DocResumePolls)
	}
	if res.DocLaterPolls <= res.DocResumePolls {
		t.Errorf("no more reads after the page was shown again (%d, then %d): polling did not start again", res.DocResumePolls, res.DocLaterPolls)
	}
}

// TestShellBridge checks the page in the iOS app: it says hello, shows the
// hub's name as text on the Hubs button, asks the app for the switcher,
// stops polling while hidden and reads once at once when shown again, and
// sets up no Web Push.
func TestShellBridge(t *testing.T) {
	res := runShellPage(t, "ok")
	if res.Agents != 1 {
		t.Errorf("agents shown = %d, want 1", res.Agents)
	}
	if res.Hello == nil || res.Hello.Version != 1 || !strings.Contains(strings.Join(res.Hello.Features, ","), "visibility") {
		t.Errorf("hello = %+v", res.Hello)
	}
	if res.Hubs.Hidden || res.Hubs.Text != "work <b>mac</b>" || strings.Contains(res.Hubs.HTML, "<b>") {
		t.Errorf("Hubs button = %+v, want it shown with the name as text", res.Hubs)
	}
	if !strings.Contains(strings.Join(res.Sent, ","), "switcher") {
		t.Errorf("sent %q, want a switcher request", res.Sent)
	}
	// The header gives way to the floating bar at the bottom.
	if !res.Layout.App || res.Layout.Header > 1 || !res.Layout.Dock || !res.Layout.ConnInDock || !res.Layout.Fits {
		t.Errorf("layout = %+v, want no header and the floating bar with the connection status", res.Layout)
	}
	if got := strings.Join(res.More, "|"); got != "Digestdigest plugin|Clean upRemove worktrees that are done|Reload the appLoads this hub's page again|ThemeSystem" {
		t.Errorf("More sheet = %q, want the hub's own plugin page, clean up, reload and the theme", got)
	}
	if res.ShownPolls < 2 {
		t.Errorf("only %d reads while shown", res.ShownPolls)
	}
	if res.HiddenPolls != 0 {
		t.Errorf("%d reads while hidden, want none", res.HiddenPolls)
	}
	if res.ResumePolls < 1 || res.ResumePolls > 3 {
		t.Errorf("%d reads just after it was shown again, want the state and the screen once", res.ResumePolls)
	}
	if res.SW {
		t.Error("the page set up Web Push in the iOS app")
	}
	if strings.Join(res.SwitchTicks, ",") != "haptic selection" || res.WebTick {
		t.Errorf("toggling a Switch sent %q and web tick = %v, want one haptic through the app", res.SwitchTicks, res.WebTick)
	}
	if !res.StaysWithKeyboard || !res.CanSwipe {
		t.Errorf("page stays with the keyboard open and ignores swipe = %v, can swipe after closing = %v", res.StaysWithKeyboard, res.CanSwipe)
	}
	checkPageVisibility(t, res)
}

func TestShellLaunch(t *testing.T) {
	for _, bridge := range []string{"launch", "late"} {
		t.Run(bridge, func(t *testing.T) {
			res := runShellPage(t, bridge)
			if bridge == "launch" && !res.Mounted {
				t.Error("hello arrived before the dashboard mounted")
			}
			if res.Height == 0 || res.Agents != 1 || res.ShownPolls < 2 {
				t.Errorf("dashboard height %d, agents %d, polls %d: did not load on launch", res.Height, res.Agents, res.ShownPolls)
			}
			if !res.Layout.Dock || res.Layout.Header > 1 || res.Hubs.Text != "work" {
				t.Errorf("expected the hub switcher without the browser header, got %+v", res.Layout)
			}
			if res.HiddenPolls != 0 || res.ResumePolls == 0 {
				t.Errorf("hidden polls %d, resume polls %d", res.HiddenPolls, res.ResumePolls)
			}
		})
	}
}

// TestShellBridgeMissing: an app that never answers hello, rejects it or offers no features,
// leaves the page as it is in Safari: agents shown, no Hubs button, hidden
// events of the app ignored, and polling that stops and starts with the
// page's own visibility.
func TestShellBridgeMissing(t *testing.T) {
	for _, bridge := range []string{"none", "reject", "limited"} {
		t.Run(bridge, func(t *testing.T) {
			res := runShellPage(t, bridge)
			if res.Agents != 1 {
				t.Errorf("agents shown = %d, want 1", res.Agents)
			}
			if !res.Hubs.Hidden {
				t.Errorf("Hubs button shown without a bridge: %+v", res.Hubs)
			}
			if res.Layout.App || res.Layout.Header < 40 || res.Layout.Dock || res.Layout.ConnInDock {
				t.Errorf("layout = %+v, want the header as in Safari and no floating bar", res.Layout)
			}
			if strings.Join(res.Sent, ",") != "hello" {
				t.Errorf("sent %q, want only hello", res.Sent)
			}
			if res.HiddenPolls == 0 {
				t.Error("a hidden event from no app stopped polling")
			}
			checkPageVisibility(t, res)
		})
	}
}
