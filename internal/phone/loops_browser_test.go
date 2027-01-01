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

func TestCompactLoopInAgents(t *testing.T) {
	const stub = mobileStub + `<script>
state.loops = [
  {key:"other/audit", repo:"other", name:"audit", on:true, can_run:true, unread:12,
   schedule:"every 24h", next:"in 3h", week:"$2", last:{text:"Result: report\nFound <img>."}},
  {key:"other/daily", repo:"other", name:"daily".repeat(6), busy:2, next:"in 1h"},
];
</script>`
	const check = mobileHelpers + `
    await until(() => $(".loopBody"), "loops under the agent");
    const row = $(".loop");
    const agentRow = row.closest(".group").querySelector(".agent");
    const height = agentRow.offsetHeight;
    check(row.offsetHeight >= 44 && row.offsetHeight <= 52, "loop height: " + row.offsetHeight);
    check(row.innerText.includes("in 3h") && row.innerText.includes("12 unread"), "missing summary: " + row.innerText);
    check(!row.querySelector(".report, .loopActions") && !$(".repoHead .loopCount"), "details or count under All");
    check($('[data-loop="other/daily"]').innerText.includes("2 running"), "no running count");

    await click(".loopBody");
    check($(".loopBody").ariaExpanded === "true" && $(".loopActions [data-loop-act=run]"), "no controls");
    check(row.innerText.includes("every 24h") && row.innerText.includes("$2 in 7 days"), "no details");
    check($(".report .full").textContent === "Found <img>." && !$(".report img"), "wrong result");
    check(mobilePosts.length === 1 && mobilePosts[0][0] === "api/loops/other/audit/read", "wrong read");

    await click(".loopBody");
    check($(".loopBody").ariaExpanded === "false" && !$(".loopActions") && mobilePosts.length === 1, "did not fold");
    check(agentRow.offsetHeight === height, "agent resized");

    await click('[data-loop="other/daily"] .loopBody');
    check($(".loopActions") && !$(".report") && mobilePosts.length === 1, "opening a loop without a report");
` + mobileEnd
	testMobilePage(t, stub, check, "--window-size=390,844")
}

func TestRunNowInAgents(t *testing.T) {
	const stub = mobileStub + `<script>
state.loopRunAgent = true;
state.loops = [{key:"other/audit", repo:"other", name:"audit", on:true, can_run:true,
  harness:"claude-code", model:"opus", effort:"low", schedule:"every 24h"}];
const fetchOther = window.fetch;
window.fetch = async (path, opts) => {
  const response = await fetchOther(path, opts);
  if (path.endsWith("/run") && mobilePosts.length === 1) return new Response("Try later", {status:503});
  return response;
};
</script>`
	const check = mobileHelpers + `
    await click(".loopBody");
    await click("[data-loop-act=run]");
    await until(() => $("#onceHarness"), "Run now choices");
    check($("#onceGo").textContent === "Run now" && $("#onceSheet").textContent.includes("tokens"), "missing confirmation");
    check($("#onceHarness option").textContent.includes("claude-code · opus · low"), "missing loop defaults");
    await input("#onceHarness", "codex");
    await input("#onceModel", "gpt");
    await input("#onceEffort", "high");
    $("#onceForm").requestSubmit();
    $("#onceForm").requestSubmit();
    await until(() => $("#onceSheet .failure")?.textContent.includes("Try later"), "failed request");
    check(mobilePosts.length === 1 && $("#onceEffort").value === "high", "duplicate or lost choices");

    await click("#onceGo");
    await until(() => !$("#onceSheet"), "successful retry");
    const [path, body] = mobilePosts[1];
    check(path === "api/loops/other/audit/run" && body.harness === "codex" && body.model === "gpt" && body.effort === "high", "wrong run " + JSON.stringify(mobilePosts));

    await click("[data-loop-act=run]");
    check($("#onceHarness").value === "" && !$("#onceModel"), "previous picks carried over");
    await click("#onceSheet > header > button:first-of-type");
    check(mobilePosts.length === 2, "cancel started a run");
` + mobileEnd
	testMobilePage(t, stub, check, "--window-size=390,844", "--force-prefers-reduced-motion")
}

func TestLoopRepoCounts(t *testing.T) {
	const stub = mobileStub + `<script>
state.loops = Array.from({length:12}, (_, i) => ({
  key:"long/audit"+i, repo:"long", owner:repo, name:"audit"+i, on:i>0, unread:i===0 ? 2 : 0,
  last:{text:i===0 ? "Found a match" : "Nothing"},
}));
state.loops.push({key:"other/daily", repo:"other", name:"daily"});
</script>`
	const check = mobileHelpers + `
    await click(".filters .loopsFilter");
    const group = ".group:has(.add[aria-label='New work in " + repo + "'])";
    const head = group + " .toggle";
    check([...document.querySelectorAll(".toggle")].every(el => el.ariaExpanded === "false"), "repo starts open");
    check($(head + " .loopCount").textContent === "(12)" && $(head + " .unread").textContent === "2 unread", "wrong counts");
    check($(head).scrollWidth <= $(head).clientWidth + 1 && $(head).offsetHeight <= 48, "long repo split the count");

    await click('[aria-label="Search loops"]');
    await input(".search input", "found a match");
    check($(head).ariaExpanded === "true" && $(head + " .loopCount").textContent === "(1)", "search hid the match");
    check($(".report").offsetHeight > 0 && !mobilePosts.length, "search opened or hid the report");
    await click('[aria-label="Close search"]');
    check($(head).ariaExpanded === "false", "search left repo open");

    await click(head);
    check($(group + " .loop").offsetHeight > 0 && !$(head + " .unread"), "repo did not open");
    check($('.group:has([aria-label="New work in other"]) .toggle').ariaExpanded === "false", "other repo opened too");
    state.loops.splice(1, 1);
    window.dispatchEvent(new Event("online"));
    await until(() => $(head + " .loopCount").textContent === "(11)", "updated count");
    check($(head).ariaExpanded === "true" && !mobilePosts.length, "refresh closed the repo or marked reports read");

    await click(head);
    await click(".filters .allFilter");
    check($(head).ariaExpanded === "true" && !$(head + " .loopCount"), "Loops changed All");
` + mobileEnd
	testMobilePage(t, stub, check, "--window-size=320,640")
}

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
    await click(".repoHead .toggle");
    check(reads===0,"loaded prompts with the dashboard");
    await click(".loop [data-loop-act=prompt]");
    check($("#promptSheet .failure")?.textContent.includes("Missing prompt file"),"missing error");
    await click("#promptSheet .failure button");
    const body=$("#promptSheet > section");
    check($("#promptSheet .full")?.textContent===promptText&&!body.querySelector("img"),"prompt wasn't plain text");
    check(body.scrollWidth<=body.clientWidth+1,"long prompt overflowed");
    await click("#promptSheet > header > button:first-of-type");
    check($(".loopBody").ariaExpanded==="false"&&$(".loop .unread"),"opened the report");
    await click(".templates [data-loop-act=prompt]");
    check($("#promptSheet .full")?.textContent==="Shared template.","wrong template prompt");
    await click("#promptSheet > header > button:first-of-type");
    check(reads===3&&mobilePosts.length===0,"viewing prompts sent extra requests");
` + mobileEnd
	testMobilePage(t, stub, check, "--window-size=320,640")
}

// Removing a loop with more settings needs a second question, after the hub's
// answer. With another list open it can not show, and a message says so.
func TestLoopNotRemoved(t *testing.T) {
	const stub = mobileStub + `<script>
state.loops = [{key: "app/audit", repo: "app", owner: "me/app", name: "audit", on: true, can_run: true}];
let answerRemove;
const removeFetch = window.fetch;
window.fetch = async (path, opts) => {
  if (path !== "api/loops" || opts.method !== "POST") return removeFetch(path, opts);
  mobilePosts.push([path, JSON.parse(opts.body)]);
  await new Promise(r => answerRemove = r);
  return Response.json({confirm: "[loops.audit] in config.toml also sets every"});
};
</script>`
	testMobilePage(t, stub, mobileHelpers+`
    await click(".filters .loopsFilter");
    await click(".repoHead .toggle");
    await click(".loopBody");
    await click(".loop [data-loop-act=remove]");
    await click(choice + " section button");
    await until(() => answerRemove, "the request");

    await click(".repoHead .toggle");
    await click(".repoHead .toggle");
    check($(".loop [data-loop-act=remove]").disabled, "can remove again while waiting");

    await click('#home header [aria-label="More"]');
    await until(() => $(choice)?.textContent.includes("Theme"), "the menu");
    answerRemove();
    await until(() => document.body.innerText.includes("audit not removed: [loops.audit] in config.toml also sets every"), "the message");

    check($(choice).textContent.includes("Theme"), "the question took the place of the menu");
    check(mobilePosts.length === 1 && !mobilePosts[0][1].force, "removed without a yes: " + JSON.stringify(mobilePosts));
`+mobileEnd, "--window-size=390,844", "--force-prefers-reduced-motion")
}

// loopLists has the repos and the loops in the list, in order.
const loopLists = `
    const repos = () => [...document.querySelectorAll("#agents .repoName")].map(el => el.textContent).join();
    const loops = () => [...document.querySelectorAll("#agents .loop")].map(el => el.dataset.loop).join();
`

// Under All, a repo with loops but no agents is not in the list until work
// starts there. The Loops tab and a search still have it.
func TestLoopReposWithoutAgents(t *testing.T) {
	const stub = mobileStub + `<script>
state.agents = [];
state.repos = ["me/app", "me/quiet"];
state.loops = [
  {key:"app/audit", repo:"app", owner:"me/app", name:"audit", on:true},
  {key:"quiet/daily", repo:"quiet", owner:"me/quiet", name:"daily", on:true, busy:1, unread:1},
];
</script>`
	const check = mobileHelpers + loopLists + `
    await until(() => $("#agents .empty"), "the empty list");
    check(repos() === "" && $("#agents .empty b").textContent === "No agents running", "a repo without agents shows: " + repos());

    await click(".filters .loopsFilter");
    await click(".group:first-of-type .toggle");
    await click(".group:last-of-type .toggle");
    check(repos() === "me/app,me/quiet" && loops() === "app/audit,quiet/daily", "the Loops tab lacks a repo: " + repos());

    await click(".filters .allFilter");
    await click('[aria-label="Search agents"]');
    await input(".search input", "daily");
    check(repos() === "me/quiet" && loops() === "quiet/daily", "the search found " + repos() + " " + loops());

    await click('[aria-label="Close search"]');
    check(repos() === "", "the repos stay after the search: " + repos());

    state.agents = [{name:"fix", repo:"me/app", pane:"w1:p1", status:"idle"}];
    window.dispatchEvent(new Event("online"));
    await until(() => $("#agents .agent"), "the new agent");
    check(repos() === "me/app" && loops() === "app/audit", "wrong list with an agent: " + repos() + " " + loops());
` + mobileEnd
	testMobilePage(t, stub, check, "--window-size=320,640")
}

// The hub sends no owner for a loop whose repo is only on another machine.
// The agents there have the full name, so the loop goes under them, unless
// two repos can be the one.
func TestLoopRepoOnAnotherMachine(t *testing.T) {
	const stub = mobileStub + `<script>
const remote = (name, repo) => ({name, repo, pane:name + "@vm-1", machine:"vm-1", status:"working"});
state.agents = [remote("loop-audit", "me/app"), remote("fix", "me/myapp")];
state.repos = [];
state.loops = [{key:"app/audit", repo:"app", name:"audit", on:true}];
</script>`
	const check = mobileHelpers + loopLists + `
    await until(() => $("#agents .agent"), "the agents");
    check(repos() === "me/app,me/myapp" && loops() === "app/audit", "wrong list: " + repos() + " " + loops());
    check($(".loop").closest(".group").querySelector(".repoName").textContent === "me/app", "the loop is under the wrong repo");

    state.agents.push(remote("other", "you/app"));
    window.dispatchEvent(new Event("online"));
    await until(() => repos() === "me/app,me/myapp,you/app", "the second app");
    check(loops() === "", "the loop is under one of two repos with its name");

    await click(".filters .loopsFilter");
    await click(".repoHead .toggle");
    check(repos() === "app" && loops() === "app/audit", "the Loops tab lacks the loop: " + repos() + " " + loops());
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
    await click(".repoHead .toggle");
    await until(()=>$(".loop"),"loop row");
    check($(".loop small").textContent.includes("codex · gpt"),"row lacks the loop's harness and model");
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

// The loop editor shows your keys, with what the loop has without them as
// the default, and sends only what you changed. A template has its own
// editor, and one no loop uses can be removed. An older hub says so, and
// so does one where machine sync owns the loop. A reload that fails keeps
// what you typed.
func TestLoopEditInThePage(t *testing.T) {
	const stub = mobileStub + `<script>
state.repos = ["app"];
state.loopTemplates = ["gone", "old", "ux"];
state.loops = [{key:"app/ux", repo:"app", owner:"app", name:"ux", on:true, can_run:true, schedule:"at 07:00 on sat"},
  {key:"app/deps", repo:"app", owner:"app", name:"deps", on:true, can_run:true, schedule:"at 08:00 on sat"},
  {key:"app/synced", repo:"app", owner:"app", name:"synced", on:true, can_run:false, schedule:"every 24h"}];
let offline = false;
const fetchOther = window.fetch;
window.fetch = async (path,opts) => {
  if(offline && opts.method === "GET" && path.endsWith("/settings")) throw new TypeError("Load failed");
  if(opts.method === "GET" && path === "api/loops/app/deps/settings") return Response.json({
    file:"~/.config/hagos/config.toml", mine:{at:["08:00"], prompt:"Deps.", harness:"codex"}, inherited:{days:["sat"], effort:"high"}, repo_harness:"claude-code", on:true});
  if(opts.method === "GET" && path === "api/loops/app/synced/settings") return Response.json({
    file:"~/.config/hagos/config.toml", mine:{}, on:true, read_only:"app/synced comes from hub.toml, which hagos machine sync writes: change it on the Mac that syncs"});
  if(opts.method === "GET" && path === "api/loops/app/ux/settings") return Response.json({
    file:"~/.config/hagos/config.toml", mine:{prompt_file:"loops/ux.md", model:"gpt"},
    inherited:{at:["07:00"], days:["sat"], model:"opus", max_waiting:1}, on:true, template:"ux",
    prompt_file:"~/.config/hagos/loops/ux.md", repo_harness:"codex"});
  if(opts.method === "GET" && path === "api/loop-templates/ux") return Response.json({
    file:"~/.config/hagos/loops/ux.md", mine:{every:"72h", backoff:true}, template:"ux", prompt:"Improve <b>it</b>.", used_by:["app/ux"]});
  if(opts.method === "GET" && path === "api/loop-templates/old") return Response.json({
    file:"~/.config/hagos/loops/old.md", mine:{at:["01:00"]}, template:"old", prompt:"Old.", used_by:[]});
  if(opts.method === "GET" && path === "api/loop-templates/gone") return new Response("404 page not found", {status:404});
  return fetchOther(path,opts);
};
</script>`
	const check = mobileHelpers + `
    await click(".filters .loopsFilter");
    await click(".repoHead .toggle");
    const open = async s => { await click(s); await until(()=>$("#editForm"),"editor for "+s); };
    const save = async n => { await click("#editSave"); await until(()=>!$("#editSheet"),"editor closed"); check(mobilePosts.length===n,"posts: "+JSON.stringify(mobilePosts)); };
    await open('[aria-label="Edit app/ux"]');
    check($("#editSheet").textContent.includes("saved in ~/.config/hagos/config.toml"),"no file");
    check($("#editOften").value===""&&$("#editOften option").textContent==="Default (at 07:00 on sat)","schedule default: "+$("#editOften option").textContent);
    check($("#edit-model").value==="gpt"&&$("#edit-model option").textContent==="Default (opus)","model");
    check($("#edit-harness option").textContent.includes("codex")&&$("#editMaxWaiting").placeholder==="1","defaults");
    check($("#editPromptFile").textContent.includes("template ux")&&!$("#editPrompt"),"prompt of a template");
    await save(0);

    // Another harness drops a model it does not have.
    await open('[aria-label="Edit app/ux"]');
    await input("#edit-harness","claude-code");
    check(!$("#edit-model"),"the model of codex stays with claude-code");
    await input("#edit-harness","codex");
    check($("#edit-model").value==="","the dropped model came back");
    check($("#edit-model option").textContent==="Default (opus)","codex is the repo's harness: "+$("#edit-model option").textContent);
    await click("#editSheet > header > button:first-of-type");
    await until(()=>!$("#editSheet"),"editor closed");

    // Back online, the reload fails: the form and what you typed stay.
    await open('[aria-label="Edit app/ux"]');
    await input("#editCheck","make test");
    offline = true;
    window.dispatchEvent(new Event("online"));
    await new Promise(r=>setTimeout(r,300));
    check($("#editCheck")&&$("#editCheck").value==="make test"&&!$("#editSheet .failure"),"a failed reload took the form");
    offline = false;
    await click("#editSheet > header > button:first-of-type");
    await until(()=>!$("#editSheet"),"editor closed");

    // Your own time with the template's days: they show, and go along.
    await open('[aria-label="Edit app/deps"]');
    check($("#editOften").value==="at"&&$("[data-day=sat]").ariaPressed==="true","inherited day not shown");
    check($("#edit-effort option").textContent==="Default (high)","your harness keeps the inherited effort: "+$("#edit-effort option").textContent);
    await input("#editAt","09:00");
    await save(1);
    check(JSON.stringify(mobilePosts.at(-1)[1])==='{"every":null,"at":["09:00"],"days":["sat"]}',"own time: "+JSON.stringify(mobilePosts.at(-1)[1]));
    mobilePosts.length=0;

    // Machine sync owns it: no form, the reason.
    await click('[aria-label="Edit app/synced"]');
    await until(()=>$("#editReadOnly"),"read only");
    check(!$("#editForm")&&$("#editReadOnly").textContent.includes("machine sync"),"synced loop");
    await click("#editSheet > header > button:first-of-type");
    await until(()=>!$("#editSheet"),"editor closed");

    await open('[aria-label="Edit app/ux"]');
    await input("#editOften","every");
    await input("#editEvery"," 2h ");
    await input("#edit-model","");
    await input("#editMaxOpen","2");
    await save(1);
    let [path,body]=mobilePosts.at(-1);
    check(path==="api/loops/app/ux/settings"&&JSON.stringify(body)==='{"every":"2h","at":null,"days":null,"model":null,"max_open":2}',"edit: "+path+" "+JSON.stringify(body));

    await open('[aria-label="Edit app/ux"]');
    await input("#editOften","at");
    await input("#editAt","09:00, 14:00");
    await click("[data-day=sat]");
    await click("[data-day=mon]");
    check($("[data-day=mon]").ariaPressed==="true","day not picked");
    await input("#editMaxOpen","two");
    await click("#editSave");
    await until(()=>$("#editSheet .failure"),"bad number");
    check($("#editSheet .failure").textContent.includes("two")&&mobilePosts.length===1,"bad number sent");
    await input("#editMaxOpen","");
    await save(2);
    body=mobilePosts.at(-1)[1];
    check(JSON.stringify(body)==='{"every":null,"at":["09:00","14:00"],"days":["mon","sat"]}',"at: "+JSON.stringify(body));

    await open('[aria-label="Edit app/ux"]');
    await click("#editTemplate");
    await until(()=>$("#editPrompt"),"template editor");
    check($("#editSheet").textContent.includes("used by app/ux")&&!$("#editRemove"),"a template in use can be removed");
    check($("#editPrompt").value==="Improve <b>it</b>."&&!$("#editSheet b")&&$("#editOften").value==="every"&&$("#editEvery").value==="72h","template form");
    check(![...$("#editOften").options].some(o=>o.value===""),"a template has a default schedule");
    await input("#editPrompt","Better.");
    await input("#edit-backoff","");
    await save(3);
    [path,body]=mobilePosts.at(-1);
    check(path==="api/loop-templates/ux"&&JSON.stringify(body)==='{"prompt":"Better.","backoff":null}',"template: "+path+" "+JSON.stringify(body));

    await open('[aria-label="Edit template old"]');
    check($("#editOften").value==="at"&&$("#editAt").value==="01:00","old template");
    await click("#editRemove");
    await click(choice+" section button");
    await until(()=>mobilePosts.length===4,"remove");
    check(mobilePosts.at(-1)[0]==="api/loop-templates/old/remove","remove path "+mobilePosts.at(-1)[0]);
    await until(()=>!$("#editSheet"),"editor closed after remove");

    await click('[aria-label="Edit template gone"]');
    await until(()=>$("#editSheet .failure"),"older hub");
    check($("#editSheet .failure").textContent.includes("older Hagos"),"older hub: "+$("#editSheet .failure").textContent);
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
    for (let i = 0; i < 200 && !$("#loopSheet")?.matches("[data-open]"); i++) await wait(50);
    out.sheet = {
      open: !!$("#loopSheet")?.matches("[data-open]"), hash: location.hash, pwned: window.pwned ?? null,
      title: $("#loopSheet h1").textContent, imgs: $("#loopSheet h1").querySelectorAll("img").length,
      name: $("#loopName").value, want: $("#loopWant").value, often: $("#loopOften").value,
    };
    $("#loopOften").value = "merge";
    $("#loopForm").requestSubmit();
    for (let i = 0; i < 100 && !!$("#loopSheet")?.matches("[data-open]"); i++) await wait(50);
    out.closed = !$("#loopSheet")?.matches("[data-open]");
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
	out, err := dumpPage(exec.CommandContext(ctx, bin, "--headless=new", "--disable-gpu", "--no-first-run",
		"--no-default-browser-check", "--user-data-dir="+t.TempDir(), "--window-size=500,844",
		"--virtual-time-budget=20000", "--dump-dom", srv.URL+"/#repeat/1-a"))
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
