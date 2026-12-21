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

func TestLoopPromptInThePage(t *testing.T) {
	const stub = mobileStub + `<script>
state.loopTemplates = ["audit"];
state.loops = [{key:"app/audit", repo:"app", owner:"me/app", name:"audit", on:true,
  can_run:true, unread:1, last:{text:"Result: report\nUnrelated report."}}];
const promptText = "Look at <img src=x>\n\n  " + "x".repeat(500);
const fetchOther = window.fetch;
let reads = 0;
window.fetch = async (path,opts) => {
  if(opts.method === "GET" && path === "api/loops/app/audit/prompt"){
    reads++;
    if(reads === 1) return new Response("Missing prompt file", {status:404});
    return Response.json({prompt:promptText});
  }
  if(opts.method === "GET" && path === "api/loops/templates/audit"){
    reads++;
    return Response.json({prompt:"Shared template."});
  }
  return fetchOther(path,opts);
};
</script>`
	const check = mobileHelpers + `
    await click(".filters .loopsFilter");
    check(reads===0,"loaded prompts with the dashboard");
    await click(".loop [data-loop-act=prompt]");
    check($("#promptSheet .failure")?.textContent.includes("Missing prompt file"),"missing error");
    await click("#promptSheet .failure button");
    const body=$("#promptSheet .sheetBody");
    check($("#promptSheet .full")?.textContent===promptText&&!body.querySelector("img"),"prompt wasn't plain text");
    check(body.scrollWidth<=body.clientWidth+1,"long prompt overflowed");
    await click("#promptSheet .close");
    check($(".loopBody").ariaExpanded==="false"&&$(".loop .unread"),"opened the report");
    await click(".templates [data-loop-act=prompt]");
    check($("#promptSheet .full")?.textContent==="Shared template.","wrong template prompt");
    await click("#promptSheet .close");
    check(reads===3&&mobilePosts.length===0,"viewing prompts sent extra requests");
` + mobileEnd
	testMobilePage(t, stub, check, "--window-size=320,640")
}

// A loop shows its own harness and model. Run once starts with them, and
// sends the harness you pick instead. New loop sends the one you pick.
func TestLoopAgentInThePage(t *testing.T) {
	const stub = mobileStub + `<script>
state.repos = ["app"];
state.loops = [{key:"app/deps", repo:"app", owner:"app", name:"deps", on:false,
  can_run:false, schedule:"every 24h", harness:"codex", model:"gpt"}];
const fetchOther = window.fetch;
window.fetch = async (path,opts) => {
  if(opts.method === "GET" && path === "api/loops/choices?repo=app") return Response.json({loops:[]});
  return fetchOther(path,opts);
};
</script>`
	const check = mobileHelpers + `
    await click(".filters .loopsFilter");
    await until(()=>$(".loop"),"loop row");
    check($(".loop .loopBody small").textContent.includes("codex · gpt"),"row lacks the loop's harness and model");
    await click("[data-loop-act=once]");
    await until(()=>$("#onceSheet"),"run once sheet");
    check($("#onceHarness option").textContent.includes("(codex · gpt)"),"no loop's own in the picker: "+$("#onceHarness option").textContent);
    await input("#onceHarness","claude-code");
    check(!$("#onceModel"),"model picker for a harness without models");
    await click("#onceGo");
    await until(()=>mobilePosts.length===1,"run once");
    const [path,body]=mobilePosts[0];
    check(path==="api/loops/once"&&body.repo==="app"&&body.name==="deps"&&body.harness==="claude-code"&&body.model===""&&body.effort==="","wrong run once "+JSON.stringify(body));
    await until(()=>!$("#onceSheet"),"sheet closed");
    await click("#addLoop");
    await until(()=>$("#loopSheet"),"new loop sheet");
    check($("#loopHarness").value==="","new loop must start with the repo's harness");
    await input("#loopName","ux");
    await input("#loopWant","Make the UX better");
    await input("#loopHarness","codex");
    await input("#loopModel","gpt");
    await click("#loopGo");
    await until(()=>mobilePosts.length===2,"new loop");
    const nl=mobilePosts[1][1];
    check(mobilePosts[1][0]==="api/loops/new"&&nl.name==="ux"&&nl.harness==="codex"&&nl.model==="gpt","wrong new loop "+JSON.stringify(nl));
` + mobileEnd
	testMobilePage(t, stub, check, "--window-size=320,640")
}

// repeatCheck runs in the page, opened at #repeat/<id> as a "Make it a
// loop?" notification opens it: it waits for the New loop sheet, notes
// what it shows, picks After each merge and sends it.
const repeatCheck = `<script>
(async () => {
  const wait = ms => new Promise(r => setTimeout(r, ms));
  const $ = s => document.querySelector(s);
  const out = {};
  try {
    for (let i = 0; i < 200 && !$("#loopSheet")?.open; i++) await wait(50);
    out.sheet = {
      open: $("#loopSheet")?.open, hash: location.hash, pwned: window.pwned ?? null,
      title: $("#loopTitle").textContent, imgs: $("#loopTitle").querySelectorAll("img").length,
      name: $("#loopName").value, want: $("#loopWant").value, often: $("#loopOften").value,
    };
    $("#loopOften").value = "merge";
    $("#loopForm").requestSubmit();
    for (let i = 0; i < 100 && $("#loopSheet")?.open; i++) await wait(50);
    out.closed = !$("#loopSheet")?.open;
  } catch (e) {
    out.error = String(e);
  }
  const pre = document.createElement("pre");
  pre.id = "test-result";
  pre.textContent = JSON.stringify(out);
  document.body.append(pre);
})();
</script>`

// TestRepeatInThePage opens the real phone app in headless Chrome as the
// "Make it a loop?" notification does. It is skipped without Chrome,
// except in CI.
func TestRepeatInThePage(t *testing.T) {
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
	app := strings.Replace(string(page), "</body>", repeatCheck+"\n</body>", 1)

	var mu sync.Mutex
	var posted []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "POST" && r.URL.Path == "/api/loops/new":
			data, _ := io.ReadAll(r.Body)
			var body map[string]any
			_ = json.Unmarshal(data, &body)
			mu.Lock()
			posted = append(posted, body)
			mu.Unlock()
			fmt.Fprint(w, `{"id":"j1","message":"ok"}`)
		case r.URL.Path == "/":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, app)
		case r.URL.Path == "/api/state":
			fmt.Fprint(w, `{"agents":[],"repos":["app"],"repoDirs":[],"kinds":["claude-code"],"choices":{},"jobs":[],"loops":[],"pages":[],"machines":[],"drafts":[]}`)
		case r.URL.Path == "/api/loops/repeat/1-a":
			fmt.Fprint(w, `{"repo":"<img src=x onerror=\"window.pwned=1\">app","name":"do-a-review","prompt":"Do a <b>review</b>","at":"2026-12-15T09:40:00+01:00"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin, "--headless=new", "--disable-gpu", "--no-first-run",
		"--no-default-browser-check", "--user-data-dir="+t.TempDir(),
		"--virtual-time-budget=20000", "--dump-dom", srv.URL+"/#repeat/1-a").Output()
	if err != nil {
		t.Fatalf("chrome: %v", err)
	}
	m := regexp.MustCompile(`(?s)<pre id="test-result">(.*?)</pre>`).FindSubmatch(out)
	if m == nil {
		t.Fatalf("the page wrote no result:\n%s", out)
	}
	var res struct {
		Sheet struct {
			Open              bool
			Hash, Title       string
			Pwned             any
			Imgs              int
			Name, Want, Often string
		}
		Closed bool
		Error  string
	}
	if err := json.Unmarshal([]byte(html.UnescapeString(string(m[1]))), &res); err != nil {
		t.Fatalf("%v: %s", err, m[1])
	}
	if res.Error != "" {
		t.Fatal(res.Error)
	}
	s := res.Sheet
	if !s.Open || s.Hash != "" || s.Name != "do-a-review" || s.Want != "Do a <b>review</b>" || s.Often != "day" {
		t.Errorf("sheet = %+v, want it open with the prompt and every day, and the hash gone", s)
	}
	if s.Pwned != nil || s.Imgs != 0 || !strings.Contains(s.Title, "Make it a loop?") {
		t.Errorf("title = %q, %d imgs, pwned %v: the repo's name must be text", s.Title, s.Imgs, s.Pwned)
	}
	mu.Lock()
	defer mu.Unlock()
	if !res.Closed || len(posted) != 1 || posted[0]["every"] != "merge" || posted[0]["at"] != "2026-12-15T09:40:00+01:00" || posted[0]["name"] != "do-a-review" {
		t.Errorf("closed %v, posted %v", res.Closed, posted)
	}
}
