package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image/png"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/cdp"
	"github.com/haplydev/hagos/internal/proxy"
)

// pickPage is an app behind a login: with the session cookie it shows a
// title whose click handler must not run while picking.
const pickPage = `<!doctype html><html><head><title>app</title></head><body style="margin:0">
<div style="height:1500px">filler</div>
<h1 id="title" style="color:rgb(255,0,0);margin:20px;width:200px;height:40px" onclick="window.appClicked=true">Hello</h1>
<div id="corner" style="position:fixed;right:0;bottom:0;width:80px;height:80px;background:rgb(0,200,0)"></div>
</body></html>`

// The picker in a real Chrome: the proxy adds it to the page, a click
// picks the title (and does not reach the app), the note goes to the
// PickFunc, and pickShots finds the element on a new load of the page,
// behind the login with the page's cookie.
func TestPickInChrome(t *testing.T) {
	if testing.Short() {
		t.Skip("starts Chrome")
	}
	home, _ := os.UserHomeDir()
	bin, err := cdp.Find(home)
	if err != nil {
		t.Skip(err)
	}
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		if c, err := r.Cookie("session"); err != nil || c.Value != "ok" {
			fmt.Fprint(w, "<p>log in</p>")
			return
		}
		fmt.Fprint(w, pickPage)
	}))
	defer app.Close()
	port := app.Listener.Addr().(*net.TCPAddr).Port

	var mu sync.Mutex
	var got []proxy.Picks
	r := proxy.NewStaticRouter(map[string]proxy.Route{
		"127.0.0.1": {Host: "127.0.0.1", Name: "eng-1", Repo: "myapp", Port: port, Pick: true},
	}, nil)
	r.Pick = func(_ proxy.Route, p proxy.Picks) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		got = append(got, p)
		return "Sent the note to claude in eng-1.", nil
	}
	srv := httptest.NewServer(r)
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	b, err := cdp.Launch(ctx, bin)
	if err != nil {
		t.Skip(err)
	}
	defer b.Close()
	page, err := b.NewPage(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer page.Close()
	call := func(method string, params any) json.RawMessage {
		t.Helper()
		raw, err := page.Call(ctx, method, params)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	eval := func(expr string) json.RawMessage {
		t.Helper()
		var res struct {
			Result struct {
				Value json.RawMessage `json:"value"`
			} `json:"result"`
			ExceptionDetails any `json:"exceptionDetails"`
		}
		_ = json.Unmarshal(call("Runtime.evaluate", map[string]any{"expression": expr, "returnByValue": true, "awaitPromise": true}), &res)
		if res.ExceptionDetails != nil {
			t.Fatalf("%s: %v", expr, res.ExceptionDetails)
		}
		return res.Result.Value
	}
	waitFor := func(expr string) {
		t.Helper()
		for range 100 {
			if string(eval(expr)) == "true" {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatalf("never true: %s", expr)
	}
	call("Page.enable", nil)
	call("Emulation.setDeviceMetricsOverride", map[string]any{"width": 800, "height": 600, "deviceScaleFactor": 1, "mobile": false})
	call("Network.enable", nil)
	call("Network.setCookies", map[string]any{"cookies": []map[string]any{{"name": "session", "value": "ok", "url": srv.URL}}})
	call("Page.navigate", map[string]any{"url": srv.URL + "/page"})
	waitFor(`!!document.querySelector('hagos-pick') && !!document.getElementById('title')`)

	// Pick mode with the key, then a real click on the title.
	for _, typ := range []string{"keyDown", "keyUp"} {
		call("Input.dispatchKeyEvent", map[string]any{"type": typ, "modifiers": 9, "code": "KeyP", "key": "P", "windowsVirtualKeyCode": 80})
	}
	var rect struct{ X, Y float64 }
	_ = json.Unmarshal(eval(`(() => { const e = document.getElementById('title'); e.scrollIntoView({block:'center'});
		const r = e.getBoundingClientRect(); return {x: r.left + r.width/2, y: r.top + r.height/2}; })()`), &rect)
	for _, typ := range []string{"mouseMoved", "mousePressed", "mouseReleased"} {
		call("Input.dispatchMouseEvent", map[string]any{"type": typ, "x": rect.X, "y": rect.Y, "button": "left", "clickCount": 1})
	}
	shadow := `document.querySelector('hagos-pick').shadowRoot`
	waitFor(shadow + `.querySelector('.form').style.display === 'block'`)
	if string(eval(`!!window.appClicked`)) != "false" {
		t.Error("the click reached the app while picking")
	}
	eval(`(() => { const s = ` + shadow + `; s.querySelector('textarea').value = 'should be blue'; s.querySelector('.form button.main').click(); })()`)
	waitFor(shadow + `.querySelectorAll('li').length === 1`)
	// The tray keeps the note over a reload.
	call("Page.reload", nil)
	waitFor(`!!document.querySelector('hagos-pick') && ` + shadow + `.querySelectorAll('li').length === 1`)
	eval(`[...` + shadow + `.querySelectorAll('.panel button.main')].find(b => b.textContent.startsWith('Send')).click()`)
	waitFor(shadow + `.querySelector('.msg').textContent === 'Sent the note to claude in eng-1.'`)
	if string(eval(shadow+`.querySelectorAll('li').length`)) != "0" {
		t.Error("the tray kept the sent note")
	}

	mu.Lock()
	if len(got) != 1 || len(got[0].Notes) != 1 {
		mu.Unlock()
		t.Fatalf("picks = %+v", got)
	}
	p := got[0]
	mu.Unlock()
	n := p.Notes[0]
	if n.Note != "should be blue" || n.Selector != "#title" || n.URL != srv.URL+"/page" ||
		n.Styles["color"] != "rgb(255, 0, 0)" || n.Styles["margin"] != "20px 20px 20px 20px" || n.Styles["size"] != "200×40" ||
		!strings.Contains(n.HTML, ">Hello</h1>") {
		t.Errorf("note = %+v", n)
	}
	if p.Width != 800 || p.Height != 600 || len(p.Cookies) != 1 {
		t.Errorf("picks = %+v", p)
	}

	// The screenshot: the title and pickPad around it, behind the login.
	shots, err := pickShots(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	if len(shots) != 1 || shots[0].data == nil {
		t.Fatalf("shots = %+v", shots)
	}
	img, err := png.Decode(bytes.NewReader(shots[0].data))
	if err != nil {
		t.Fatal(err)
	}
	// The title is 20px from the left edge and the page ends 20px below
	// it (the window cannot scroll further), so the pad is 20 there: the
	// picture stays inside the window.
	if sz := img.Bounds().Size(); sz.X != 20+200+pickPad || sz.Y != pickPad+40+20 {
		t.Errorf("screenshot is %v, want %dx%d", sz, 20+200+pickPad, pickPad+40+20)
	}
	// The title's text is red: it must be in the picture, not the filler.
	red := false
	for x := 0; x < img.Bounds().Dx() && !red; x++ {
		for y := 0; y < img.Bounds().Dy(); y++ {
			if r, g, bl, _ := img.At(x, y).RGBA(); r>>8 > 200 && g>>8 < 60 && bl>>8 < 60 {
				red = true
				break
			}
		}
	}
	if !red {
		t.Error("no red title text in the screenshot")
	}

	// The picker's own button is not in a screenshot of the corner.
	p.Notes[0].Selector = "#corner"
	shots, err = pickShots(ctx, p)
	if err != nil || len(shots) != 1 || shots[0].data == nil {
		t.Fatalf("corner: %+v %v", shots, err)
	}
	img, err = png.Decode(bytes.NewReader(shots[0].data))
	if err != nil {
		t.Fatal(err)
	}
	// The button sits 28px from the right and bottom edges, the middle of
	// the green corner; the picture starts pickPad left of and above it.
	bx, by := img.Bounds().Dx()-28, img.Bounds().Dy()-28
	if r, g, bl, _ := img.At(bx, by).RGBA(); r>>8 > 60 || g>>8 < 150 || bl>>8 > 60 {
		t.Errorf("the corner is %d,%d,%d where the picker's button would be, not green", r>>8, g>>8, bl>>8)
	}

	// An element that is not on a new load gets a reason.
	p.Notes[0].Selector = "#gone"
	shots, err = pickShots(ctx, p)
	if err != nil || len(shots) != 1 || shots[0].data != nil || !strings.Contains(shots[0].why, "not on a new load") {
		t.Errorf("gone element: %+v %v", shots, err)
	}
}
