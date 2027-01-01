package phone

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/cdp"
)

// testChrome is the one Chrome that all browser tests share. To start one
// takes seconds, a new tab takes milliseconds. Each test has a tab in its own
// browser context, so it sees no storage from another test.
var testChrome struct {
	sync.Mutex
	browser *cdp.Browser
}

// sharedChrome starts Chrome for the first test that asks, and again when it
// has crashed, so one crash does not fail all later tests.
func sharedChrome(t *testing.T) *cdp.Browser {
	t.Helper()
	if testing.Short() || os.Getenv("TEST_NO_BROWSER") != "" {
		t.Skip("starts Chrome")
	}
	bin := findChrome()
	if bin == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("no Chrome or Chromium on this CI runner")
		}
		t.Skip("no Chrome or Chromium on this machine")
	}

	testChrome.Lock()
	defer testChrome.Unlock()
	if testChrome.browser != nil {
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		defer cancel()
		if _, err := testChrome.browser.Call(ctx, "", "Browser.getVersion", nil); err == nil {
			return testChrome.browser
		}
		testChrome.browser.Close()
		testChrome.browser = nil
	}

	// The first start on a fresh CI machine reads all of Chrome from a slow
	// disk, and can take longer than Launch waits. The next one does not.
	var b *cdp.Browser
	var err error
	for range 3 {
		b, err = cdp.Launch(t.Context(), bin,
			"--disable-gpu",
			// Many tabs run side by side, and all must act as the one in front.
			"--disable-background-timer-throttling",
			"--disable-backgrounding-occluded-windows",
			"--disable-renderer-backgrounding",
		)
		if err == nil {
			break
		}
		t.Logf("chrome did not start: %v", err)
	}
	if err != nil {
		t.Fatal(err)
	}
	testChrome.browser = b
	return b
}

// closeChrome stops the shared Chrome. TestMain calls it after the last test.
func closeChrome() {
	testChrome.Lock()
	defer testChrome.Unlock()
	if testChrome.browser != nil {
		testChrome.browser.Close()
		testChrome.browser = nil
	}
}

// emulate turns Chrome's own flags, as the tests write them, into settings
// for one tab. What no flag names has a fixed value, not the machine's: GitHub's
// Macs ask for reduced motion, and then there is no slide to test.
func emulate(flags []string) (metrics, media map[string]any, err error) {
	width, height := 800, 600
	motion, scheme := "no-preference", "light"
	for _, flag := range flags {
		size, isSize := strings.CutPrefix(flag, "--window-size=")
		switch {
		case isSize:
			if _, err := fmt.Sscanf(size, "%d,%d", &width, &height); err != nil {
				return nil, nil, fmt.Errorf("%s: %w", flag, err)
			}
		case flag == "--force-prefers-reduced-motion":
			motion = "reduce"
		case flag == "--force-prefers-no-reduced-motion":
			motion = "no-preference"
		case flag == "--force-dark-mode":
			scheme = "dark"
		default:
			return nil, nil, fmt.Errorf("%s is not a flag the shared Chrome can set for one tab; add it to emulate", flag)
		}
	}

	metrics = map[string]any{"width": width, "height": height, "deviceScaleFactor": 1, "mobile": false}
	media = map[string]any{"features": []map[string]string{
		{"name": "prefers-reduced-motion", "value": motion},
		{"name": "prefers-color-scheme", "value": scheme},
	}}
	return metrics, media, nil
}

// pageResult opens url in a tab and gives the text of the element that
// matches result, as soon as the page has made it. The page's clock runs as
// fast as its work allows, for at most budget.
func pageResult(t *testing.T, url, result string, budget time.Duration, flags ...string) string {
	t.Helper()
	metrics, media, err := emulate(flags)
	if err != nil {
		t.Fatal(err)
	}

	b := sharedChrome(t)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	page, err := b.NewPage(ctx)
	if err != nil {
		t.Fatalf("chrome: %v", err)
	}
	defer page.Close()

	for _, c := range []struct {
		method string
		params map[string]any
	}{
		{"Emulation.setDeviceMetricsOverride", metrics},
		{"Emulation.setEmulatedMedia", media},
		{"Emulation.setFocusEmulationEnabled", map[string]any{"enabled": true}},
		// The clock stands still until the page is there: an empty tab would
		// use up the whole budget at once.
		{"Emulation.setVirtualTimePolicy", map[string]any{"policy": "pause"}},
		{"Page.navigate", map[string]any{"url": url}},
		{"Emulation.setVirtualTimePolicy", map[string]any{"policy": "pauseIfNetworkFetchesPending", "budget": budget.Milliseconds()}},
	} {
		if _, err := page.Call(ctx, c.method, c.params); err != nil {
			t.Fatalf("chrome: %v", err)
		}
	}

	text, err := readResult(ctx, b, page, result)
	if err != nil {
		t.Fatalf("%v (the page had %s of its own time)", err, budget)
	}
	return text
}

// readResult waits for the element that matches result, and gives its text.
func readResult(ctx context.Context, b *cdp.Browser, page *cdp.Page, result string) (string, error) {
	selector, _ := json.Marshal(result)
	read := map[string]any{"returnByValue": true, "expression": "document.querySelector(" + string(selector) + ")?.textContent ?? null"}
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for over := false; ; {
		var got struct {
			Result struct{ Value *string }
		}
		raw, err := page.Call(ctx, "Runtime.evaluate", read)
		if err != nil {
			// A page that is just being replaced by the next gives an error
			// too, but then Chrome itself still answers.
			if _, gone := b.Call(ctx, "", "Browser.getVersion", nil); gone != nil {
				return "", fmt.Errorf("chrome: %w", err)
			}
		}
		if err == nil && json.Unmarshal(raw, &got) == nil && got.Result.Value != nil {
			return *got.Result.Value, nil
		}
		if over {
			return "", fmt.Errorf("the page wrote no %s", result)
		}

		select {
		case e := <-page.Events:
			over = e.Method == "Emulation.virtualTimeBudgetExpired"
		case <-tick.C:
		}
	}
}

// A test says at once that Chrome has crashed. Uses its own Chrome so it runs
// in parallel and does not restart the shared one.
func TestChromeCrash(t *testing.T) {
	t.Parallel()
	if testing.Short() || os.Getenv("TEST_NO_BROWSER") != "" {
		t.Skip("starts Chrome")
	}
	bin := findChrome()
	if bin == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("no Chrome or Chromium on this CI runner")
		}
		t.Skip("no Chrome or Chromium on this machine")
	}

	b, err := cdp.Launch(t.Context(), bin, "--disable-gpu")
	if err != nil {
		t.Fatal(err)
	}
	closed := false
	defer func() {
		if !closed {
			b.Close()
		}
	}()

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	page, err := b.NewPage(ctx)
	if err != nil {
		t.Fatal(err)
	}
	closed = true
	b.Close()

	if _, err := readResult(ctx, b, page, "#result"); err == nil {
		t.Error("read a page of a Chrome that is gone")
	}
	if ctx.Err() != nil {
		t.Error("it tried until the time was over")
	}
}

func TestEmulate(t *testing.T) {
	metrics, media, err := emulate([]string{"--window-size=390,844", "--force-dark-mode"})
	if err != nil || metrics["width"] != 390 || metrics["height"] != 844 || fmt.Sprint(media) != "map[features:[map[name:prefers-reduced-motion value:no-preference] map[name:prefers-color-scheme value:dark]]]" {
		t.Errorf("got %v, %v, %v", metrics, media, err)
	}

	for _, flag := range []string{"--window-size=390", "--lang=nb"} {
		if _, _, err := emulate([]string{flag}); err == nil {
			t.Errorf("%s is ignored, want an error", flag)
		}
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
