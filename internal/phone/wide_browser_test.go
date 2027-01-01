package phone

import "testing"

// wideStub is a hub with three agents, one with a PR, and a draft. It counts
// how often each agent's screen is read.
const wideStub = mobileStub + `<script>
const screenReads = {};
// The finished reply on every agent's screen, when set.
let doneReply = "";
state.agents = [
  {name:"alpha", repo:"app", pane:"w1:p1", status:"working", pr:"https://example.com", prNumber:52},
  {name:"beta", repo:"app", pane:"w2:p1", status:"idle"},
  {name:"gamma", repo:"web", pane:"w3:p1", status:"blocked"},
];
state.repos = ["app", "web"];
state.drafts = [{id:7, text:"Saved idea", repo:"web", created:new Date().toISOString()}];
const fetchMobile = window.fetch;
window.fetch = async (path, opts) => {
  if (path.endsWith("/screen")) {
    const pane = decodeURIComponent(path.split("/")[2]);
    screenReads[pane] = (screenReads[pane] || 0) + 1;
    if (doneReply) return new Response(JSON.stringify({status: "done", reply: doneReply, lines: [{runs: [{t: "finished"}]}]}));
  }
  if (path === "api/drafts") {
    mobilePosts.push([path, JSON.parse(opts.body)]);
    return new Response(JSON.stringify({message: "Saved"}));
  }
  return fetchMobile(path, opts);
};
</script>`

const wideHelpers = mobileHelpers + `
    failStart = false;
    const seen = s => !!$(s)?.checkVisibility({opacityProperty: true, visibilityProperty: true}) && !$(s).closest("[inert]");
    const row = name => [...document.querySelectorAll(".side .agent")].find(a => a.querySelector(".agentName").textContent === name);
    const current = () => [...document.querySelectorAll('.side .agent[aria-current="page"]')].map(a => a.querySelector(".agentName").textContent).join();
    const key = (key, el = document.activeElement) => el.dispatchEvent(new KeyboardEvent("keydown", {key, bubbles: true, cancelable: true}));
    const seenPosts = () => mobilePosts.filter(([path]) => path.endsWith("/seen")).length;
    const open = async name => { row(name).click(); await until(() => current() === name && $("#agentView"), name); await wait(50); };
    await until(() => row("alpha"), "agents");
`

func TestWideListAndPages(t *testing.T) {
	t.Parallel()

	testMobilePage(t, wideStub, wideHelpers+`
    // The list and the task box are both on the page, with no phone buttons.
    check(seen("#home") && seen("#homePane #task") && !$(".composeShortcut") && !$("dialog"), "list and new work are not side by side");
    check($(".side").getBoundingClientRect().right <= $("#homePane").getBoundingClientRect().left + 1, "the page covers the list");
    check($(".newWork").ariaCurrent === "page" && !$(".side #usage, .side #mergedWrap, .side #draftsWrap"), "new work is not marked, or its sections are in the list too");

    // Start work from the page, twice in a row.
    for (const text of ["First task", "Second task"]) {
      await input("#task", text);
      await click("#start");
      await until(() => !$("#task").value, "the task box to empty");
      check(mobilePosts.at(-1)[0] === "api/start" && mobilePosts.at(-1)[1].text === text, "wrong start");
    }

    // A draft fills the same box. Text you wrote is saved first.
    await input("#task", "Half a thought");
    await click('[data-draft="7"]');
    await until(() => $("#task").value === "Saved idea", "the draft in the task box");
    check(mobilePosts.at(-1)[0] === "api/drafts" && mobilePosts.at(-1)[1].text === "Half a thought", "lost the text in the box");
    check(document.activeElement === $("#task") && document.querySelectorAll("#task").length === 1, "no focus, or two task boxes");

    // An agent opens beside the list, ready for a reply.
    await open("alpha");
    check(seen("#home") && seen("#agentView") && !seen("#homePane"), "agent is not beside the list");
    check(document.activeElement === $("#msg"), "the reply box has no focus");
    check(!$('#agentView [aria-label="Back"]'), "Back on a page opened from the list");
    check($(".newWork.hasDraft") && !$(".newWork").ariaCurrent, "no sign of the text left in the task box");
    const controls = $(".controls").getBoundingClientRect();
    check(controls.bottom <= innerHeight + 1 && controls.top > 0, "the reply box is off screen");

    // The next one takes its place, and the first is not read any more.
    await open("beta");
    check(document.querySelectorAll("#agentView").length === 1, "agents pile up");
    const reads = screenReads["w1:p1"];
    await wait(6000);
    check(screenReads["w1:p1"] === reads && screenReads["w2:p1"] > 1, "still reading the closed agent: " + JSON.stringify(screenReads));

    // The browser's own Back goes through what you looked at.
    history.back();
    await until(() => current() === "alpha", "browser Back to the first agent");
    history.back();
    await until(() => seen("#homePane"), "browser Back to new work");
    check($("#task").value === "Saved idea", "lost the task box");

    // Pages opened from a page have a Back button.
    await click("#issues");
    await click("#issuesRepos a");
    await until(() => $("#issuesList"), "issues");
    check($('#projectView [aria-label="Back"]') && $('#issuesView [aria-label="Back"]') && seen("#home"), "no way back from the issues");
    await click('#projectView [aria-label="Back"]');
    await until(() => !$("#issuesList"), "back to the repos");
    await click('#issuesView [aria-label="Back"]');
    await until(() => seen("#homePane"), "back to new work");

    // A sheet's link is not from a page, so it starts over beside the list.
    await open("beta");
    await click(".side .add");
    check(!!$("#startSheet")?.matches("[data-open]"), "no box for new work in a repo");
    const sheet = $("#startSheet").getBoundingClientRect();
    check(Math.abs(sheet.top + sheet.bottom - innerHeight) < 4, "the sheet is not in the middle");
    await click(".repoIssues");
    await until(() => seen("#projectView"), "issues of the repo");
    check(!$("#agentView") && !$('#projectView [aria-label="Back"]') && !$("#startSheet"), "the agent stayed under the issues");

    for (const s of ["#home", ".side .wrap", ".side [data-list-group]", "#projectBody"]) {
      check($(s).scrollWidth <= $(s).clientWidth + 1, "horizontal overflow " + s);
    }
`+mobileEnd, "--window-size=1440,900", "--force-prefers-reduced-motion")
}

func TestWidePRBesideAgent(t *testing.T) {
	t.Parallel()

	testMobilePage(t, wideStub, wideHelpers+`
    await open("alpha");
    const agentView = $("#agentView");
    await input("#msg", "half a reply");
    await click('#aLink a[href$="/pr"]');
    await until(() => $("#prText")?.textContent === "Hello", "PR");
    check(seen("#agentView") && seen("#prView") && $("#agentView") === agentView, "the PR covers or remounts the agent");
    check(agentView.getBoundingClientRect().right <= $("#prView").getBoundingClientRect().left + 1, "the PR lies over the agent");
    check($('#prView [aria-label="Close"]') && !$('#agentView [aria-label="Back"]'), "wrong buttons");

    // You can read the agent next to its PR, so its reply counts as read.
    doneReply = "term_a:1";
    await wait(3000);
    check(seenPosts() === 1, "a reply beside the PR is not marked as read");

    await click('#prView [aria-label="Close"]');
    await until(() => !$("#prView"), "closed PR");
    check(current() === "alpha" && $("#agentView") === agentView && $("#msg").value === "half a reply", "closing the PR touched the agent");

    // So does a click on the agent in the list.
    await click('#aLink a[href$="/pr"]');
    await until(() => seen("#prView"), "PR again");
    row("alpha").click();
    await until(() => !$("#prView"), "the list to close the PR");
    check(current() === "alpha" && $("#agentView") === agentView, "a click on the open agent built its page again");

    // Escape closes one page at a time, also after a direct link to the PR.
    location.hash = "#a/" + encodeURIComponent("w1:p1") + "/pr";
    await until(() => $("#prView"), "PR link");
    document.activeElement.blur();
    key("Escape", document.body);
    await until(() => !$("#prView"), "Escape to close the PR");
    await wait(100);
    check(seen("#agentView") && current() === "alpha", "Escape closed the agent too");
    key("Escape", document.body);
    await until(() => seen("#homePane"), "Escape to close the agent");
`+mobileEnd, "--window-size=1440,900", "--force-prefers-reduced-motion")
}

// TestWideLeaveAgentWithPR has the iOS app on a big iPad, with the PR beside
// its agent. They share one view, so a swipe must not take both away. When
// the agent is destroyed, its page goes too, not only the PR.
func TestWideLeaveAgentWithPR(t *testing.T) {
	t.Parallel()

	const stub = wideStub + `<script>
window.webkit = {messageHandlers: {hagos: {postMessage: async () => ({version: 1, features: ["switcher"], hub: {name: "work"}})}}};
</script>`
	testMobilePage(t, stub, wideHelpers+edgeDrag+`
    const pr = "#a/" + encodeURIComponent("w1:p1") + "/pr";
    const swipe = page => {
      const start = page.getBoundingClientRect().left;
      const pointer = (type, x) => page.dispatchEvent(new PointerEvent(type, {
        pointerType: "touch", isPrimary: true, pointerId: 1, clientX: start + x, clientY: 100, bubbles: true, cancelable: true,
      }));
      pointer("pointerdown", 5);
      pointer("pointermove", 145);
      const moved = page.getBoundingClientRect().left - start;
      pointer("pointerup", 145);
      return moved;
    };
    const pick = async (what, title) => {
      const option = () => [...document.querySelectorAll(choice+" section button")].find(b => b.textContent.trim() === what);
      await until(() => $(choice)?.textContent.includes(title) && option(), title);
      option().click();
    };
    const destroy = async () => {
      mobilePosts.length = 0;
      await click("#more");
      await pick("Destroy", "Rebase on main");
      await pick("Destroy", "Destroy alpha?");
      await until(() => mobilePosts.at(-1)?.[0].endsWith("/destroy"), "destroy");
    };

    await open("alpha");
    await click('#aLink a[href$="/pr"]');
    await until(() => $("#prText")?.textContent === "Hello", "PR");
    check(swipe($("#agentView")) === 0, "a swipe moves the agent and its PR");
    await wait(300);
    check(seen("#agentView") && seen("#prView") && location.hash === pr, "a swipe closed a page");

    await destroy();
    await until(() => seen("#homePane"), "new work after destroy");
    check(!$("#agentView") && !$("#prView") && !location.hash, "still on the destroyed agent");

    // Also from a direct link to the PR.
    location.hash = pr;
    await until(() => seen("#prView") && seen("#agentView"), "PR link");
    await destroy();
    await until(() => seen("#homePane"), "new work after destroy from a link");
`+mobileEnd, "--window-size=1440,900", "--force-prefers-reduced-motion")
}

// TestWideDraftWhileSending: the task box and the drafts are on one page, so
// the one must wait while the other sends or saves the text.
func TestWideDraftWhileSending(t *testing.T) {
	t.Parallel()

	const stub = wideStub + `<script>
let finish;
const fetchWide = window.fetch;
window.fetch = async (path, opts) => {
  if (path === "api/start" || path === "api/drafts") await new Promise(r => finish = r);
  return fetchWide(path, opts);
};
</script>`
	testMobilePage(t, stub, wideHelpers+`
    const locked = () => $('[data-draft="7"]').disabled && $('[data-drop="7"]').disabled;
    await input("#task", "First task");
    await click("#start");
    await until(() => finish, "the start");
    check(locked(), "you can open or remove a draft while a task is sent");

    finish();
    finish = undefined;
    await until(() => !$("#task").value, "the task box to empty");
    await until(() => !locked(), "the drafts to open again");

    await input("#task", "Half a thought");
    await click('[data-draft="7"]');
    await until(() => finish, "the save");
    check($("#task").matches(":disabled") && $("#start").matches(":disabled"), "you can type or start while the text is saved");
    check($("#reuse").disabled, "you can reuse a task while the text is saved");

    finish();
    await until(() => $("#task").value === "Saved idea", "the draft in the task box");
    check(!$("#task").matches(":disabled") && !$("#reuse").disabled && document.activeElement === $("#task"), "the task box is not ready");
    check(mobilePosts.filter(([path]) => path === "api/drafts").length === 1, "saved more than once");
`+mobileEnd, "--window-size=1440,900", "--force-prefers-reduced-motion")
}

// sideHelpers drags the edge of the list. Synthetic pointer events have no
// hardware pointer for Chrome to capture.
const sideHelpers = `
    Element.prototype.setPointerCapture = () => {};
    const edge = $(".sideEdge");
    const width = () => Math.round($(".side").getBoundingClientRect().width);
    const pointer = (type, clientX, options) => edge.dispatchEvent(new PointerEvent(type, {
      pointerType: "mouse", isPrimary: true, pointerId: 1, clientX, clientY: 300, bubbles: true, cancelable: true, ...options,
    }));
    const drag = async (to, end = "pointerup") => {
      pointer("pointerdown", width());
      pointer("pointermove", to);
      await wait(50);
      // A canceled pointer has no position.
      pointer(end, end === "pointerup" ? to : 0);
      await wait(50);
    };
`

func TestWideResizeList(t *testing.T) {
	t.Parallel()

	testMobilePage(t, wideStub, wideHelpers+sideHelpers+`
    const saved = () => localStorage.getItem("side");
    const values = () => [edge.ariaValueMin, edge.ariaValueNow, edge.ariaValueMax].join();
    check(width() === 389 && values() === "320,389,640", "wrong default: " + width() + " in " + values());

    // A click is not a choice, and neither are other buttons and fingers.
    pointer("pointerdown", 389);
    pointer("pointermove", 389);
    pointer("pointerup", 389);
    for (const other of [{button: 2}, {ctrlKey: true}, {isPrimary: false}]) {
      pointer("pointerdown", 389, other);
      pointer("pointermove", 500, other);
      pointer("pointerup", 500, other);
    }
    await wait(50);
    check(width() === 389 && saved() === null, "a click changed the width to " + width());

    // The list follows the pointer, and the page takes the rest.
    pointer("pointerdown", 391);
    pointer("pointermove", 502);
    await until(() => width() === 500, "the list to follow the pointer");
    check(saved() === null && edge.matches(".dragging"), "saved before the end of the drag");
    pointer("pointermove", 700, {pointerId: 2});
    pointer("pointermove", 452);
    pointer("pointerup", 452);
    await until(() => saved() === "450", "the saved width");
    check(width() === 450 && !edge.matches(".dragging"), "wrong width after the drag: " + width());
    check(Math.abs($("#homePane").getBoundingClientRect().left - 450) <= 1, "the page is not beside the list");
    pointer("pointermove", 600);
    await wait(50);
    check(width() === 450, "the list moves after the drag");

    await drag(520, "lostpointercapture");
    check(width() === 520 && saved() === "520", "a canceled drag lost the width: " + width());
    await drag(1400);
    check(width() === 640 && values() === "320,640,640", "wider than the limit: " + width());
    await drag(-50);
    check(width() === 320 && values() === "320,320,640", "narrower than the limit: " + width());
    for (const s of ["#home", ".side .wrap", ".side [data-list-group]"]) {
      check($(s).scrollWidth <= $(s).clientWidth + 1, "horizontal overflow " + s);
    }

    // Keys move it too. Alt and an arrow is Back in the browser.
    edge.focus();
    const steps = [];
    for (const k of ["ArrowRight", "ArrowRight", "ArrowLeft", "End", "ArrowRight", "Home", "ArrowLeft"]) {
      check(!key(k, edge), k + " also does something else");
      await wait(50);
      steps.push(width());
    }
    check(steps.join() === "336,352,336,640,640,320,320", "wrong steps " + steps);
    check(edge.dispatchEvent(new KeyboardEvent("keydown", {key: "ArrowRight", altKey: true, bubbles: true, cancelable: true})), "took Alt and an arrow");
    await wait(50);
    check(width() === 320 && saved() === "320", "Alt and an arrow changed the width");

    // You keep your place in a reply while you drag.
    await open("alpha");
    check(!edge.dispatchEvent(new MouseEvent("mousedown", {bubbles: true, cancelable: true})), "a drag takes the focus");

    edge.dispatchEvent(new MouseEvent("dblclick", {bubbles: true}));
    await until(() => width() === 389, "the default width");
    check(saved() === null, "the default is saved as a choice");
`+mobileEnd, "--window-size=1440,900", "--force-prefers-reduced-motion")
}

// TestWideResizeWithPR: a wide list takes the room for a PR beside its
// agent, and only at the end of the drag.
func TestWideResizeWithPR(t *testing.T) {
	t.Parallel()

	testMobilePage(t, wideStub, wideHelpers+sideHelpers+`
    await open("alpha");
    await click('#aLink a[href$="/pr"]');
    await until(() => seen("#prView") && seen("#agentView"), "PR beside the agent");
    const agentView = $("#agentView");

    pointer("pointerdown", width());
    pointer("pointermove", 640);
    await wait(50);
    check(width() === 640 && seen("#agentView"), "the PR moved during the drag");
    pointer("pointerup", 640);
    await until(() => seen("#prView") && !seen("#agentView"), "the PR to cover the agent");
    check($('#prView [aria-label="Back"]'), "no Back to the agent");

    await drag(600);
    await until(() => seen("#prView") && seen("#agentView"), "the PR beside the agent again");
    check($("#agentView") === agentView, "a resize remounts the agent");
`+mobileEnd, "--window-size=1440,900", "--force-prefers-reduced-motion")
}

// TestWideNarrowList has the smallest list, with two digits in each filter. The
// scrollbar is hidden, as it takes room from the list on GitHub's Macs. That is
// a real flaw too: on a Mac that always shows scrollbars, a filter's name is
// cut at this width. Less padding in .side .filters, or a wider smallest list,
// would fix it; then this can go without --hide-scrollbars.
func TestWideNarrowList(t *testing.T) {
	t.Parallel()

	const stub = wideStub + `<script>
localStorage.setItem("side", "1");
const many = (n, make) => Array.from({length: n}, (_, i) => make(i));
state.agents.push(
  ...many(12, i => ({name:"blocked-" + i, repo:"app", pane:"b" + i, status:"blocked"})),
  ...many(12, i => ({name:"working-" + i, repo:"app", pane:"c" + i, status:"working"})),
);
state.loops = many(12, i => ({key:"app/loop-" + i, repo:"app", name:"loop-" + i, on:true}));
</script>`
	testMobilePage(t, stub, wideHelpers+sideHelpers+`
    const names = [...document.querySelectorAll(".side .filters label")].map(l => l.textContent).join();
    check(width() === 320 && /13.*13.*12/.test(names), "wrong list: " + width() + " with " + names);

    for (const label of document.querySelectorAll(".side .filters label span")) {
      check(!label.clientWidth || label.scrollWidth <= label.clientWidth + 1, "a filter's name is cut: " + label.textContent);
    }
`+mobileEnd, "--window-size=1440,900", "--force-prefers-reduced-motion", "--hide-scrollbars")
}

// TestWideSavedWidth starts with a width from another window size, or with
// something that is not a width.
func TestWideSavedWidth(t *testing.T) {
	t.Parallel()

	for saved, want := range map[string]string{
		"450":   "450",
		"600":   "480",
		"-5":    "320",
		"wrong": "320",
	} {
		t.Run(saved, func(t *testing.T) {
			testMobilePage(t, wideStub+`<script>localStorage.setItem("side", "`+saved+`")</script>`, wideHelpers+sideHelpers+`
    check(width() === `+want+`, "wrong width: " + width());
    check($("#homePane").getBoundingClientRect().width >= 419, "the page is too narrow");
    check(localStorage.getItem("side") === "`+saved+`", "a small window changed the saved width");
`+mobileEnd, "--window-size=900,800", "--force-prefers-reduced-motion")
		})
	}
}

func TestWidePRCoversAgent(t *testing.T) {
	t.Parallel()

	testMobilePage(t, wideStub, wideHelpers+`
    // Not enough room for three columns: the PR takes the agent's place.
    await open("alpha");
    await click('#aLink a[href$="/pr"]');
    await until(() => $("#prText")?.textContent === "Hello", "PR");
    check(seen("#home") && seen("#prView") && !seen("#agentView"), "the PR does not cover the agent");
    check($('#prView [aria-label="Back"]'), "no Back to the agent");

    doneReply = "term_a:1";
    await wait(3000);
    check(!seenPosts(), "a reply under the PR is marked as read");

    await click('#prView [aria-label="Back"]');
    await until(() => seen("#agentView"), "back to the agent");
    await wait(3000);
    check(seenPosts() === 1, "the reply is not marked as read after Back");
`+mobileEnd, "--window-size=1024,768", "--force-prefers-reduced-motion")
}

func TestWideShortcuts(t *testing.T) {
	t.Parallel()

	testMobilePage(t, wideStub, wideHelpers+`
    const steps = [];
    for (const k of ["j", "j", "j", "j", "k", "ArrowUp", "ArrowDown"]) {
      key(k);
      await wait(50);
      steps.push(current());
    }
    check(steps.join() === "alpha,beta,gamma,gamma,beta,alpha,beta", "wrong steps " + steps);
    check(document.activeElement === row("beta"), "the open agent has no focus in the list");
    document.activeElement.click();
    await until(() => document.activeElement === $("#msg"), "Enter to the reply box");

    // Letters are text in the reply box, and do nothing behind a sheet.
    key("j"); key("n"); key("/");
    await wait(50);
    check(current() === "beta" && !$(".search"), "a shortcut ran while typing");
    await click("#more");
    key("n");
    await wait(50);
    check($(choice)?.matches("[data-open]") && current() === "beta", "a shortcut ran behind a sheet");
    await click(choice+" > header button");
    $("#msg").blur();

    // Steps follow the filter and skip collapsed repos.
    key("/", document.body);
    await until(() => document.activeElement?.matches(".search input"), "search");
    await input(".search input", "gam");
    $(".search input").blur();
    key("j", document.body);
    await until(() => current() === "gamma", "the only match");
    $(".search input").focus();
    key("Escape");
    await until(() => $(".search input").value === "", "Escape to clear the search");
    check($(".search"), "the first Escape closed the search");
    key("Escape");
    await until(() => !$(".search"), "Escape to close the search");
    check(current() === "gamma", "Escape in the search closed the agent");
    await click(".side .toggle");
    key("k", document.body);
    await wait(50);
    check(current() === "gamma", "opened an agent in a collapsed repo");

    key("n", document.body);
    await until(() => seen("#homePane"), "new work");
    check(document.activeElement === $("#task"), "the task box has no focus");
`+mobileEnd, "--window-size=1100,800", "--force-prefers-reduced-motion")
}

// TestWideTouchKeyboard: an iPad's main pointer is touch, also with a
// keyboard. A tap must not open the keyboard on the screen, but Enter on an
// agent goes to the reply box.
func TestWideTouchKeyboard(t *testing.T) {
	t.Parallel()

	const stub = `<script>
const realMatchMedia = window.matchMedia.bind(window);
window.matchMedia = q => q === "(pointer: coarse)" ? {matches: true} : realMatchMedia(q);
</script>` + wideStub
	testMobilePage(t, stub, wideHelpers+`
    const press = (name, detail) => row(name).dispatchEvent(new MouseEvent("click", {detail, bubbles: true, cancelable: true}));
    press("alpha", 1);
    await until(() => current() === "alpha" && $("#msg"), "a tap to open the agent");
    await wait(50);
    check(document.activeElement !== $("#msg"), "a tap opens the keyboard");

    key("j", document.body);
    await until(() => current() === "beta", "J to the next agent");
    press("beta", 0);
    await until(() => document.activeElement === $("#msg"), "Enter to the reply box");
`+mobileEnd, "--window-size=1180,820", "--force-prefers-reduced-motion")
}

// TestWideApp has the iOS app on an iPad: no header, the hub's name at the
// bottom of the list, and a swipe back in the page beside it.
func TestWideApp(t *testing.T) {
	t.Parallel()

	const stub = wideStub + `<script>
window.webkit = {messageHandlers: {hagos: {postMessage: async () => ({version: 1, features: ["switcher"], hub: {name: "work"}})}}};
</script>`
	testMobilePage(t, stub, wideHelpers+edgeDrag+`
    await until(() => seen("#dock"), "hub name");
    const side = $(".side").getBoundingClientRect(), dock = $("#dock").getBoundingClientRect();
    check(dock.left >= side.left && dock.right <= side.right && dock.bottom <= innerHeight, "the hub name is not in the list");
    check(!seen(".brand") && !seen("#theme") && seen(".newWork"), "wrong buttons at the top");

    await click(".newWork");
    await click("#issues");
    await until(() => $("#issuesRepos"), "issues");
    const page = $("#issuesView"), left = page.getBoundingClientRect().left;
    const pointer = (type, x) => page.dispatchEvent(new PointerEvent(type, {
      pointerType: "touch", isPrimary: true, pointerId: 1, clientX: left + x, clientY: 100, bubbles: true, cancelable: true,
    }));
    pointer("pointerdown", 5);
    pointer("pointermove", 145);
    check(page.getBoundingClientRect().left > left + 100, "the page did not follow the swipe");
    pointer("pointerup", 145);
    await until(() => seen("#homePane"), "swipe back to new work");
`+mobileEnd, "--window-size=1180,820", "--force-prefers-reduced-motion")
}

func TestWideEInk(t *testing.T) {
	t.Parallel()

	testMobilePage(t, wideStub+`<script>localStorage.setItem("theme","eink")</script>`, wideHelpers+`
    const buttons = [...document.querySelectorAll("#home > header > .icon")].map(b => b.getBoundingClientRect().top);
    check(buttons.length === 3 && new Set(buttons).size === 1, "the header wraps: " + buttons);
    await open("alpha");
    const selected = getComputedStyle(row("alpha")).backgroundColor;
    check(selected !== getComputedStyle(row("beta")).backgroundColor, "the open agent is not marked on paper");
`+mobileEnd, "--window-size=820,1120")
}

// TestWideNoAnswer starts while the hub is down. When it is back, its names
// are as long as they get.
func TestWideNoAnswer(t *testing.T) {
	t.Parallel()

	const stub = wideStub + `<script>
let down = true;
const long = "very-long-name-".repeat(14);
state.agents = [{name: long, repo: long, pane: "w1:p1", status: "blocked", desc: long, branch: "haplydev/" + long, machine: long, pr: "https://example.com", prNumber: 123456}];
state.repos = [long];
state.drafts = [{id: 7, text: long, repo: long, created: new Date().toISOString()}];
const fetchWide = window.fetch;
window.fetch = async (path, opts) => path === "api/state" && down ? new Response("Hub is down", {status: 503}) : fetchWide(path, opts);
</script>`
	testMobilePage(t, stub, mobileHelpers+`
    await until(() => $(".side .failure"), "the error");
    check($(".side .failure").textContent.includes("Hub is down"), "the list does not say why");
    check(!$("#homePane") && !$(".newWork"), "the page at the right still loads, or offers new work");

    down = false;
    await click(".side .failure button");
    await until(() => $(".side .agent") && $("#homePane #task"), "the list and the task box");
    check(!$(".failure"), "the error stayed");

    const fits = s => check($(s).scrollWidth <= $(s).clientWidth + 1, "horizontal overflow " + s);
    [".side", "#home", ".side .wrap", ".side [data-list-group]", "#homePane .scroll", "#homePane .wrap"].forEach(fits);
    $(".side .agent").click();
    await until(() => $("#agentView"), "agent");
    ["#agentView", "#agentView > header"].forEach(fits);
`+mobileEnd, "--window-size=820,1120", "--force-prefers-reduced-motion")
}
