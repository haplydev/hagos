package phone

import "testing"

// hapticStub is the iOS app with the features in FEATURES. It keeps the
// haptics the page asks for in ticks, and those of the web in buzzes.
const hapticStub = `<script>
const ticks = [], buzzes = [];
// The library waits for the first real tap.
Object.defineProperty(navigator, "userActivation", {value: {hasBeenActive: true}});
navigator.vibrate = v => { buzzes.push(String(v)); return true; };
window.webkit = {messageHandlers: {hagos: {postMessage: async m => {
  if (m.type === "haptic") ticks.push(m.kind);
  return m.type === "hello" ? {version: 1, features: FEATURES, visible: true, hub: {name: "mac"}} : null;
}}}};
</script>`

// Work that fails and work that starts feel different, once each.
func TestHapticKinds(t *testing.T) {
	t.Parallel()

	const check = mobileHelpers + `
    await until(() => document.documentElement.classList.contains("app"), "the app");
    await click(".composeShortcut");
    await input("#task", "Fix it");
    ticks.length = buzzes.length = 0;

    await click("#start");
    await until(() => document.body.innerText.includes("Try later"), "the error");
    check(felt() === ERROR, "a start that failed: " + felt());

    ticks.length = buzzes.length = 0;
    await click("#start");
    await until(() => !$("#composeSheet"), "the start");
    check(felt() === SUCCESS, "a start: " + felt());
` + mobileEnd

	t.Run("app", func(t *testing.T) {
		t.Parallel()
		const stub = `<script>const FEATURES = ["switcher", "visibility", "haptic"], ERROR = "error|", SUCCESS = "success|";
const felt = () => ticks.join() + "|" + buzzes.join();</script>` + hapticStub + mobileStub
		testMobilePage(t, stub, check, "--window-size=390,844", "--force-prefers-reduced-motion")
	})

	// An app from before haptics: the page does it itself.
	t.Run("old app", func(t *testing.T) {
		t.Parallel()
		const stub = `<script>const FEATURES = ["switcher", "visibility"], ERROR = "|16,70,16,70,16", SUCCESS = "|8,90,16";
const felt = () => ticks.join() + "|" + buzzes.join();</script>` + hapticStub + mobileStub
		testMobilePage(t, stub, check, "--window-size=390,844", "--force-prefers-reduced-motion")
	})
}

// A sheet keeps what it shows while it slides away, takes no taps then, and
// does not close while it works. GitHub's Macs ask for reduced motion, and then
// there is no slide to test.
func TestSheetSlidesAway(t *testing.T) {
	t.Parallel()

	const stub = mobileStub + `<script>
failStart = false;
let finishStart;
const sheetFetch = window.fetch;
window.fetch = async (path, opts) => {
  const answer = await sheetFetch(path, opts);
  if (path === "api/start") await new Promise(r => finishStart = r);
  return answer;
};
</script>`
	testMobilePage(t, stub, mobileHelpers+`
    const starts = () => mobilePosts.filter(([path]) => path === "api/start").length;
    const escape = () => $("#startTask").dispatchEvent(new KeyboardEvent("keydown", {key: "Escape", bubbles: true, cancelable: true}));
    const close = "#startSheet > header > button:first-of-type";
    await click(".add");
    await input("#startTask", "not sent");
    await click(close);
    check($("#startSheet")?.inert && $("#startTask").value === "not sent", "the sheet is empty while it slides away");
    await until(() => !$("#startSheet"), "the sheet to go");

    // Opened again while the last one is on its way out: one sheet, and usable.
    await click(".add");
    check($("#startTask").value === "not sent", "closing lost the text");
    await click(close);
    $(".add").click();
    await wait(1000);
    check(document.querySelectorAll("#startSheet").length === 1 && !$("#startSheet").inert, "no sheet after a fast second tap");

    // It stays while it works.
    $("#startGo").click();
    await until(() => finishStart, "the start");
    escape();
    $(close)?.click();
    await wait(100);
    check($("#startSheet").matches("[data-open]"), "closed while it works");

    const button = $("#startGo");
    finishStart();
    await until(() => !$("#startSheet")?.matches("[data-open]"), "the sheet to close");
    button.click();
    await until(() => !$("#startSheet"), "the sheet to go after a start");
    check(starts() === 1, starts() + " starts");
`+mobileEnd, "--window-size=390,844", "--force-prefers-no-reduced-motion")
}

// An open question is about the page it was asked on. It closes with a no
// when the page changes.
func TestQuestionClosesWithPage(t *testing.T) {
	t.Parallel()

	testMobilePage(t, mobileStub, mobileHelpers+`
    location.hash = "#a/" + encodeURIComponent("w2:p1");
    await until(() => $("#more"), "the agent");
    await click("#more");
    await until(() => $(choice), "the actions");
    const posts = mobilePosts.length;
    location.hash = "#a/" + encodeURIComponent(agent.pane);
    await until(() => !$(choice), "the actions to close");
    check(mobilePosts.length === posts, "did something: " + JSON.stringify(mobilePosts.at(-1)));

    // And the next page can ask.
    await until(() => $("#more"), "the other agent");
    await click("#more");
    await until(() => $(choice), "the actions of the other agent");
`+mobileEnd, "--window-size=390,844", "--force-prefers-reduced-motion")
}

// "Work would be lost" comes after a request, and on a wide screen you can open
// the list's menu while you wait. The open menu stays, so it does not change
// under your finger. The new question gets a no, and a message says so.
func TestQuestionKeepsItsPlace(t *testing.T) {
	t.Parallel()

	const stub = mobileStub + `<script>
let refuse;
const askFetch = window.fetch;
window.fetch = async (path, opts) => {
  if (!path.endsWith("/destroy")) return askFetch(path, opts);
  mobilePosts.push([path, JSON.parse(opts.body)]);
  await new Promise(r => refuse = r);
  return new Response(JSON.stringify({error: "Work would be lost", lost: ["1 commit"]}), {status: 409, headers: {"Content-Type": "application/json"}});
};
</script>`
	testMobilePage(t, stub, mobileHelpers+`
    const menu = '#home header [aria-label="More"]';
    const action = name => [...document.querySelectorAll(choice + " section button")].find(b => b.textContent.startsWith(name));
    const destroy = async () => {
      refuse = undefined;
      await click("#more");
      await until(() => action("Destroy"), "the actions");
      action("Destroy").click();
      await until(() => $(choice)?.textContent.includes("This stops the agent"), "the question");
      action("Destroy").click();
      await until(() => refuse, "the request");
    };
    const missed = () => document.body.innerText.includes("question not destroyed: work would be lost");
    location.hash = "#a/" + encodeURIComponent(agent.pane);
    await until(() => $("#more"), "the agent");

    await destroy();
    await click(menu);
    await until(() => action("Theme"), "the menu");
    refuse();
    await wait(500);
    check(action("Theme") && !$(choice).textContent.includes("question: work would be lost"), "the question took the place of the menu");
    check(mobilePosts.length === 1, "destroyed without a yes");
    check(missed(), "nothing says why it was not destroyed");
    await wait(5500);
    await until(() => !missed(), "the message to go");

    // With the menu closed the question shows.
    action("Cancel").click();
    await until(() => !$(choice), "the menu to close");
    await destroy();
    refuse();
    await until(() => $(choice)?.textContent.includes("question: work would be lost"), "the question after the request");

    // Your own no needs no message.
    action("Cancel").click();
    await until(() => !$(choice), "the question to close");
    check(!missed(), "a message after your own no");
    check(mobilePosts.length === 2, "destroyed after a no");
`+mobileEnd, "--window-size=1180,820", "--force-prefers-reduced-motion")
}

// The link in the text under a title looks like a link.
func TestSheetLink(t *testing.T) {
	t.Parallel()

	testMobilePage(t, mobileStub, mobileHelpers+`
    await click(".add");
    await until(() => $("#startSheet .repoIssues"), "the link");
    const link = getComputedStyle($("#startSheet .repoIssues"));
    const text = getComputedStyle($("#startSheet .about"));
    check(link.textDecorationLine === "underline" && link.color !== text.color, "looks like text: " + link.textDecorationLine + " " + link.color);
`+mobileEnd, "--window-size=390,844", "--force-prefers-reduced-motion")
}

// A tap on a picture shows it big, with zoom. Escape closes only the picture.
func TestPictureViewer(t *testing.T) {
	t.Parallel()

	const stub = mobileStub + `<script>
const picture = document.createElement("canvas").toDataURL();
const viewFetch = window.fetch;
window.fetch = async (path, opts) => path.endsWith("/messages")
  ? new Response(JSON.stringify({status: "done", messages: [{from: "you", text: "See", shots: ["a.png"]}]}))
  : path.includes("/upload/") ? fetchPicture() : viewFetch(path, opts);
const fetchPicture = async () => new Response(await (await viewFetch(picture)).blob());
localStorage.setItem("agentMode", "chat");
</script>`
	testMobilePage(t, stub, mobileHelpers+`
    const viewer = "[data-dmk-modal][data-open][aria-label]";
    location.hash = "#a/" + encodeURIComponent(agent.pane);
    await until(() => $(".bubble .shots img"), "the picture");
    $(".bubble .shots img").click();
    await until(() => $(viewer + " img"), "the viewer");
    check($(viewer + " img").src === $(".bubble .shots img").src, "another picture: " + $(viewer + " img").src);

    // It stays zoomed in when the page behind it polls.
    const width = () => $(viewer + " img").getBoundingClientRect().width;
    const before = width();
    await click(viewer + ' [aria-label="Zoom in"]');
    await until(() => width() > before, "the zoom");
    const zoomed = width();
    await wait(6000);
    check(width() === zoomed, "the zoom went from " + zoomed + " to " + width());

    $(viewer).dispatchEvent(new KeyboardEvent("keydown", {key: "Escape", bubbles: true, cancelable: true}));
    await until(() => !$(viewer), "the viewer to close");
    check($("#agentView"), "Escape closed the page too");
`+mobileEnd, "--window-size=390,844", "--force-prefers-reduced-motion")
}

// In Safari and on the Home Screen iOS can move the page up for the keyboard,
// and then says that the window is lower too. The page still ends at the
// keyboard, with its bar on the screen.
func TestKeyboardMovesThePage(t *testing.T) {
	t.Parallel()

	testMobilePage(t, mobileStub, mobileHelpers+`
    location.hash = "#a/" + encodeURIComponent(agent.pane);
    await until(() => $(".reply textarea"), "the reply box");
    $(".reply textarea").focus();

    const full = innerHeight;
    const keyboard = (covered, moved) => {
      Object.defineProperty(window, "innerHeight", {configurable: true, value: full - moved});
      Object.defineProperties(visualViewport, {
        height: {configurable: true, value: full - covered},
        offsetTop: {configurable: true, value: moved},
      });
      visualViewport.dispatchEvent(new Event("resize"));
    };
    const split = () => $(".split").classList.contains("keyboard");

    for (const moved of [0, 50, 336]) {
      keyboard(336, moved);
      await wait(50);
      const page = $("#agentView").getBoundingClientRect();
      const bar = $("#agentView > header").getBoundingClientRect();
      check(split(), "the keyboard is not open, moved " + moved);
      check(Math.abs(page.top - moved) < 1 && Math.abs(page.height - (full - 336)) < 1, "moved " + moved + ": the page is at " + page.top + ", " + page.height + "px high");
      check(Math.abs(bar.top - moved) < 1, "moved " + moved + ": the bar is at " + bar.top);
    }

    keyboard(0, 0);
    await until(() => !split() && $("#agentView").getBoundingClientRect().height === full, "the page down again");
`+mobileEnd, "--window-size=390,844", "--force-prefers-reduced-motion")
}

// appBridge makes the page think it is in the iOS app.
const appBridge = `<script>
window.webkit = {messageHandlers: {hagos: {postMessage: async () => ({version: 1, features: ["switcher"], hub: {name: "mac"}})}}};
</script>`

// appKeyboard opens and closes the keyboard as in the iOS app: iOS moves the
// whole page up by all of the keyboard, and the window gets lower by as much.
const appKeyboard = `
    const full = innerHeight;
    const keyboard = covered => {
      $(".split").style.translate = "0 " + -covered + "px";
      Object.defineProperty(window, "innerHeight", {configurable: true, value: full - covered});
      Object.defineProperties(visualViewport, {
        height: {configurable: true, value: full - covered},
        offsetTop: {configurable: true, value: covered},
      });
      visualViewport.dispatchEvent(new Event("resize"));
    };
    const isOpen = () => $(".split").classList.contains("keyboard");
    const fitted = () => $("[data-over-keyboard]");
`

// In the iOS app the stack does not make room for the keyboard, as iOS has moved
// the page. The reply box ends at the keyboard, with no room for the home
// indicator, for an agent and for the lead of a workstream.
func TestKeyboardInTheApp(t *testing.T) {
	t.Parallel()

	const stub = appBridge + mobileStub + `<script>
const lead = {name: "pay", repo: "hagos/workstreams", pane: "w3:p1", status: "idle", kind: "claude", workstream: "pay", lead: true};
state.agents.push(lead);
state.workstreams = [{name: "pay", goal: "Pay with Vipps", status: "active", done: 0, repos: ["shop"], pieces: []}];
const stubFetch = window.fetch;
window.fetch = async (path, opts) => {
  if (path === "api/workstreams/pay") return Response.json({status: "active", plan: ""});
  if (path === "api/agents/w3%3Ap1/messages") return Response.json({status: "idle", messages: []});
  return stubFetch(path, opts);
};
</script>`
	testMobilePage(t, stub, mobileHelpers+appKeyboard+`
    // Chrome has no home indicator.
    document.documentElement.style.setProperty("--safe-area-bottom", "34px");

    for (const [hash, view, field] of [
      ["#a/" + encodeURIComponent(agent.pane), "#agentView", "#msg"],
      ["#w/pay", "#workstreamView", "#leadMsg"],
    ]) {
      location.hash = hash;
      await until(() => $(view + " " + field), "the reply box in " + view);
      const page = $(view);
      const toolbar = [...page.children].find(el => el.contains($(field)));
      const room = () => parseFloat(getComputedStyle(toolbar).paddingBottom);
      const closed = room();
      check(closed >= 34, view + ": no room for the home indicator without a keyboard: " + closed);

      $(field).focus();
      keyboard(336);
      await until(isOpen, "the keyboard in " + view);
      await wait(50);

      check(!fitted(), view + ": the stack made room too");
      check(Math.abs(page.getBoundingClientRect().height - full) < 1, view + " is " + page.getBoundingClientRect().height + "px high");
      check(Math.abs(toolbar.getBoundingClientRect().bottom - (full - 336)) < 1, view + ": the reply box ends at " + toolbar.getBoundingClientRect().bottom);
      check(room() === closed - 34, view + ": room for the home indicator over the keyboard: " + room());

      keyboard(0);
      await until(() => !isOpen() && room() === closed, "the room again in " + view);
    }
`+mobileEnd, "--window-size=390,844", "--force-prefers-reduced-motion")
}

// The same on an iPad, where the list at the side is a stack of its own.
func TestWideKeyboardInTheApp(t *testing.T) {
	t.Parallel()

	testMobilePage(t, appBridge+wideStub, wideHelpers+appKeyboard+`
    document.documentElement.style.setProperty("--safe-area-bottom", "34px");
    const rooms = () => [".side", ".navigation"].map(s => getComputedStyle($(s)).getPropertyValue("--safe-area-bottom")).join();
    check(rooms() === "34px,34px", "without a keyboard: " + rooms());

    $("#task").focus();
    keyboard(300);
    await until(isOpen, "the keyboard");
    await wait(50);

    check(!fitted(), "a stack made room too");
    check(rooms() === "0px,0px", "room for the home indicator over the keyboard: " + rooms());
`+mobileEnd, "--window-size=1180,820", "--force-prefers-reduced-motion")
}

// On an iPad, outside the app, the list ends over the keyboard, as the page
// beside it does.
func TestWideListOverKeyboard(t *testing.T) {
	t.Parallel()

	testMobilePage(t, wideStub, wideHelpers+`
    await until(() => row("alpha"), "the list");
    const bottom = () => $(".side #home").getBoundingClientRect().bottom;
    check(Math.abs(bottom() - innerHeight) < 1, "the list ends at " + bottom());

    $("#task").focus();
    Object.defineProperty(visualViewport, "height", {configurable: true, value: innerHeight - 300});
    visualViewport.dispatchEvent(new Event("resize"));
    await until(() => Math.abs(bottom() - (innerHeight - 300)) < 1, "the list over the keyboard, not at " + bottom());

    delete visualViewport.height;
    visualViewport.dispatchEvent(new Event("resize"));
    await until(() => Math.abs(bottom() - innerHeight) < 1, "the list down again");
`+mobileEnd, "--window-size=1180,820", "--force-prefers-reduced-motion")
}
