package phone

import "testing"

// A long press or a right click on a row opens its menu.
const rowHelpers = mobileHelpers + `
    const menu = () => [...document.querySelectorAll("[role=menu][data-open] [role=menuitem], [role=menu]:not([hidden]) [role=menuitem]")];
    const labels = () => menu().map(i => i.textContent).join();
    const open = async row => {
      const at = row.getBoundingClientRect();
      row.dispatchEvent(new MouseEvent("contextmenu", {bubbles: true, cancelable: true, clientX: at.left + 60, clientY: at.top + 20}));
      await until(() => menu().length, "the menu of the row");
    };
    const pick = async (row, label) => {
      await open(row);
      menu().find(i => i.textContent === label).click();
      await until(() => !menu().length, "the menu to close");
    };
    const row = name => [...document.querySelectorAll("#agents .agent")].find(a => a.querySelector("strong").textContent === name);
    const answer = async label => {
      await until(() => $(choice + " section button"), "a question");
      [...document.querySelectorAll(choice + " section button")].find(b => b.textContent === label).click();
      await wait(30);
    };
`

// The menu of an agent's row has the same Destroy as its page, with the same
// questions, and the row says when it needs you.
func TestAgentRowActions(t *testing.T) {
	t.Parallel()

	testMobilePage(t, mobileStub+`<script>
state.agents.push({name: "plain", repo: "other", pane: "w4:p1", status: "idle"});
let destroys = 0;
const rowFetch = window.fetch;
window.fetch = async (path, opts) => {
  if (!path.endsWith("/destroy")) return rowFetch(path, opts);
  mobilePosts.push([path, JSON.parse(opts.body)]);
  destroys++;
  if (destroys === 1) return Response.json({lost: ["2 commits <b>not pushed</b>"]}, {status: 409});
  if (destroys === 2) return new Response("The teardown failed", {status: 500});
  return Response.json({message: "question is gone"});
};
</script>`, rowHelpers+`
    await until(() => $(".agent"), "agents");
    const says = text => document.body.innerText.includes(text);

    check(row("question").matches("[data-marker]") && row("question").textContent.includes("Needs you"), "no mark on the one that needs you");
    check(!row("plain").matches("[data-marker]"), "a mark on one that does not need you");

    // Only what the agent has: no PR, and not the main checkout.
    await open(row("plain"));
    check(labels() === "Destroy", "without a PR: " + labels());
    menu()[0].dispatchEvent(new KeyboardEvent("keydown", {key: "Escape", bubbles: true}));
    await until(() => !menu().length, "Escape to close the menu");
    row("test").dispatchEvent(new MouseEvent("contextmenu", {bubbles: true, cancelable: true}));
    await wait(100);
    check(!menu().length, "actions for the main checkout: " + labels());

    // No at the first question, then at the second: nothing is forced.
    await pick(row("question"), "Destroy");
    await until(() => says("Destroy question?"), "the first question");
    check(!mobilePosts.length, "destroyed without a yes");
    await click(choice + " > header button");
    await until(() => !$(choice), "no");
    await wait(50);
    check(!mobilePosts.length, "destroyed after a no");

    await pick(row("question"), "Destroy");
    await answer("Destroy");
    await until(() => says("question: work would be lost") && says("<b>not pushed</b>"), "what would be lost, as text");
    await click(choice + " > header button");
    await until(() => !$(choice), "no to that too");
    check(mobilePosts.length === 1 && !mobilePosts[0][1].force, "forced it: " + JSON.stringify(mobilePosts));

    // A failure says why, and you can try again from the row.
    await pick(row("question"), "Destroy");
    await answer("Destroy");
    await until(() => says("The teardown failed"), "why it failed");
    await pick(row("question"), "Destroy");
    await answer("Destroy");
    await until(() => says("question is gone"), "the answer");
    check(mobilePosts.length === 3 && mobilePosts.every(([p]) => p === "api/agents/w1%3Ap1%40mac/destroy"), "sent " + JSON.stringify(mobilePosts));
    check(!location.hash, "left the list for " + location.hash);

    await pick(row("question"), "Open PR");
    await until(() => $("#prText")?.textContent === "Hello", "the PR");
`+mobileEnd, "--window-size=390,844", "--force-prefers-reduced-motion")
}

// Work would be lost, but you left the list while the hub thought about it. The
// question must not come over another page, and you must hear why it stands.
func TestAgentRowDestroyAfterYouLeft(t *testing.T) {
	t.Parallel()

	testMobilePage(t, mobileStub+`<script>
let lost;
const rowFetch = window.fetch;
window.fetch = async (path, opts) => {
  if (!path.endsWith("/destroy")) return rowFetch(path, opts);
  await new Promise(r => lost = r);
  return Response.json({lost: ["1 file"]}, {status: 409});
};
</script>`, rowHelpers+`
    await until(() => $(".agent"), "agents");
    await pick(row("question"), "Destroy");
    await answer("Destroy");
    await until(() => lost, "the request");
    await click(".agent:has(.status.working)");
    await until(() => $("#agentView"), "another agent");
    lost();
    await until(() => document.body.innerText.includes("question not destroyed: work would be lost"), "why it was not destroyed");
    check(!$(choice), "a question over another page");
`+mobileEnd, "--window-size=390,844", "--force-prefers-reduced-motion")
}

// You ask to destroy two agents, and the answers come in the other order. The
// question says which one it is about, and a yes forces only that one.
func TestAgentRowDestroyTwo(t *testing.T) {
	t.Parallel()

	testMobilePage(t, mobileStub+`<script>
state.agents.push({name: "second", repo: "other", pane: "w4:p1", status: "idle"});
const lost = {};
const rowFetch = window.fetch;
window.fetch = async (path, opts) => {
  if (!path.endsWith("/destroy")) return rowFetch(path, opts);
  const body = JSON.parse(opts.body);
  mobilePosts.push([path, body]);
  if (body.force) return Response.json({message: "gone"});
  await new Promise(r => lost[path.includes("w4") ? "second" : "question"] = r);
  return Response.json({lost: ["main.go"]}, {status: 409});
};
</script>`, rowHelpers+`
    await until(() => $(".agent"), "agents");
    for (const name of ["question", "second"]) {
      await pick(row(name), "Destroy");
      await answer("Destroy");
      await until(() => lost[name], "the request for " + name);
      await until(() => !$(choice), "the question to go");
    }

    lost.second();
    await until(() => $(choice)?.innerText.includes("second: work would be lost"), "the name in the question");
    lost.question();
    await until(() => document.body.innerText.includes("question not destroyed: work would be lost"), "why the other one stands");
    check($(choice).innerText.includes("second: work would be lost"), "the question changed: " + $(choice).innerText);

    await answer("Destroy anyway");
    await until(() => mobilePosts.length === 3, "the forced one");
    const forced = mobilePosts.filter(([, body]) => body.force).map(([path]) => path).join();
    check(forced === "api/agents/w4%3Ap1/destroy", "forced " + forced);
`+mobileEnd, "--window-size=390,844", "--force-prefers-reduced-motion")
}

// The menu of a loop has what its buttons do.
func TestLoopRowActions(t *testing.T) {
	t.Parallel()

	testMobilePage(t, mobileStub+`<script>
state.repos = ["app"];
state.loops = [{key: "app/deps", repo: "app", owner: "app", name: "deps", on: true, can_run: true, schedule: "every 24h"},
  {key: "app/off", repo: "app", owner: "app", name: "off", on: false, schedule: "every 24h"}];
</script>`, rowHelpers+`
    await click(".filters .loopsFilter");
    await click(".repoHead .toggle");
    await until(() => $(".loop"), "loops");
    const loop = key => $("[data-loop='" + key + "']");

    await open(loop("app/deps"));
    check(labels() === "Prompt,Edit,Run now,Pause,Remove", "on: " + labels());
    menu().find(i => i.textContent === "Pause").click();
    await until(() => mobilePosts.length === 1, "Pause");
    check(mobilePosts[0][0] === "api/loops/app/deps/pause", "sent " + JSON.stringify(mobilePosts));

    await until(() => !menu().length, "the menu to close");
    await open(loop("app/off"));
    check(labels().includes("Turn on") && labels().includes("Run once") && !labels().includes("Pause"), "off: " + labels());
    menu()[0].dispatchEvent(new KeyboardEvent("keydown", {key: "Escape", bubbles: true}));
    await until(() => !menu().length, "Escape to close the menu");

    // Remove asks first, as its button does.
    await pick(loop("app/deps"), "Remove");
    await until(() => $(choice + " section button"), "a question");
    check(mobilePosts.length === 1, "removed without a yes");
`+mobileEnd, "--window-size=390,844", "--force-prefers-reduced-motion")
}

// The button for new work says when a draft waits, also to a screen reader.
func TestDraftSign(t *testing.T) {
	t.Parallel()

	testMobilePage(t, mobileStub, mobileHelpers+`
    const label = () => $(".composeShortcut").ariaLabel;
    await until(() => $(".composeShortcut"), "the button");
    const dots = () => getComputedStyle($(".composeShortcut"), "::before").content;
    const none = dots();
    check(label() === "New work", "with no draft: " + label());

    await click(".composeShortcut");
    await input("#task", "Half a thought");
    await click("#composeSheet > header > button:first-of-type");
    await until(() => label() === "New work, with a draft", "the draft in the name");
    check(dots() !== none, "no dot for the draft");
`+mobileEnd, "--window-size=390,844", "--force-prefers-reduced-motion")
}

// The send button waits for something to send, and a double tap sends one.
func TestReplySend(t *testing.T) {
	t.Parallel()

	testMobilePage(t, mobileStub, mobileHelpers+`
    failReply = false;
    location.hash = "#a/" + encodeURIComponent(agent.pane);
    await until(() => $(sendButton), "the reply box");
    const off = () => $(sendButton).ariaDisabled === "true";
    await until(() => $("#screen")?.textContent.includes("ready"), "the terminal");
    check(off(), "can send nothing");
    await input("#msg", "  ");
    check(off(), "can send only spaces");
    $(sendButton).click();
    check(!mobilePosts.length, "sent spaces");

    await input("#msg", "go on");
    check(!off(), "can not send a text");
    $(sendButton).focus();
    const ring = getComputedStyle($(sendButton));
    check(ring.outlineStyle === "solid" && ring.outlineWidth === "2px", "no focus ring: " + ring.outline);
    $("#msg").focus();
    $(sendButton).click();
    $(sendButton).click();
    await until(() => !$("#msg").value, "an empty box");
    check(document.activeElement === $("#msg"), "the box lost the focus");
    await wait(100);
    check(mobilePosts.length === 1 && mobilePosts[0][1].text === "go on", "sent " + JSON.stringify(mobilePosts));
`+mobileEnd, "--window-size=390,844", "--force-prefers-reduced-motion")
}
