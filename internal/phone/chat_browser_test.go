package phone

import "testing"

// chatStub answers GET messages with what a machine that was taken over
// could send: markup in the text, script in a code block, links that are
// not web links, picture names that are paths or markup, and messages of
// the wrong shape. It counts the requests of each kind.
const chatStub = `<script>
const asked = {screen: 0, messages: 0};
let chatAnswer = {status: "done", reply: "term_a:7", more: 3, messages: [
  {from: "you", text: "<img src=x onerror=\"window.pwned=1\"> fix **it**", at: new Date().toISOString(),
   shots: ["a.png", "\"><img src=x onerror=window.pwned=3>.png", "../../secret.png"]},
  {from: "agent", text: "Done. See https://ok.dev/x and javascript:window.pwned=2\n` + "```" + `js\n<script>window.pwned=4<\/script>\n` + "```" + `\nRun ` + "`make check`" + `.", truncated: true},
  {from: "agent", text: {t: "<img src=x onerror=window.pwned=5>"}},
  "<img src=x onerror=window.pwned=6>",
  null,
]};
// An error answer for GET messages, when set: {status, text}.
let chatFail;
agent.machine = "vm-1";
const stubFetch = window.fetch;
window.fetch = async (path, opts) => {
  if (path.endsWith("/screen")) asked.screen++;
  if (path.endsWith("/messages")) {
    asked.messages++;
    if (chatFail) return new Response(chatFail.text, {status: chatFail.status});
    return new Response(JSON.stringify(chatAnswer));
  }
  return stubFetch(path, opts);
};
</script>`

// The agent page has a Chat and a Terminal tab. Chat shows the messages
// as bubbles, keeps what the hub sends inert, polls only its own view,
// sends the reply as seen, and is the tab the page opens with next time.
func TestChatTab(t *testing.T) {
	testMobilePage(t, mobileStub+chatStub, mobileHelpers+`
    const agent = "#a/" + encodeURIComponent("w1:p1@mac");
    location.hash = agent;
    await until(() => $("#screen") && $(".modes"), "the agent page");
    check($(".modes .terminalMode input").checked, "the page did not open with Terminal");

    const tabs = $(".modes [role=radiogroup]").getBoundingClientRect();
    check(Math.abs(tabs.height - 34) < 0.5, "the tabs are " + tabs.height + "px tall");
    for (const tab of document.querySelectorAll(".modes .mode")) {
      const box = tab.getBoundingClientRect();
      const off = box.top + box.height / 2 - (tabs.top + tabs.height / 2);
      check(Math.abs(off) < 0.5, tab.textContent + " is " + off + "px off the middle");
    }

    await click(".modes .chatMode");
    await until(() => $("#messages .bubble"), "bubbles");
    check(!$("#screen"), "the terminal stays with Chat open");
    check(localStorage.getItem("agentMode") === "chat", "the tab is not kept");
    const m = $("#messages");
    const bubbles = [...m.querySelectorAll(".bubble")];
    check(bubbles.length === 2, "bubbles: " + bubbles.map(b => b.className + " " + b.textContent).join(" | "));
    check(bubbles[0].matches(".you.last") && bubbles[1].matches(".agent.last"), "sides: " + bubbles.map(b => b.className));
    check(bubbles[0].textContent.includes('<img src=x onerror="window.pwned=1"> fix it'), "your text: " + bubbles[0].textContent);
    check(bubbles[0].querySelector("strong")?.textContent === "it", "no bold");
    check(bubbles[0].querySelector("time"), "no time");
    check(bubbles[1].querySelector("pre code")?.textContent === "<script>window.pwned=4<\/script>", "code block: " + bubbles[1].innerHTML);
    check([...bubbles[1].querySelectorAll(":not(pre) > code")].map(c => c.textContent).join() === "make check", "inline code");
    check(bubbles[1].querySelector(".cut"), "a cut message does not say so");
    check($(".earlier")?.textContent === "3 older messages are not shown.", "older: " + $(".earlier")?.textContent);
    check(window.pwned === undefined, "pwned " + window.pwned);
    check(!m.querySelector("script") && ![...m.querySelectorAll("*")].some(e => [...e.attributes].some(a => a.name.startsWith("on"))), "script or handler in the messages");
    const imgs = [...m.querySelectorAll("img")].map(i => i.getAttribute("src"));
    check(imgs.join() === "api/agents/w1%3Ap1%40mac/upload/a.png", "pictures: " + imgs);
    const links = [...m.querySelectorAll("a")].map(a => a.getAttribute("href"));
    check(links.join() === "https://ok.dev/x", "links: " + links);

    // A done agent's reply shown in Chat counts as seen.
    await until(() => mobilePosts.some(([p, b]) => p.endsWith("/seen") && b.reply === "term_a:7"), "seen");

    // Only the open tab polls.
    const screens = asked.screen, messages = asked.messages;
    await wait(5200);
    check(asked.screen === screens && asked.messages >= messages + 2, "polls: " + JSON.stringify(asked) + " after " + screens + "/" + messages);

    // Blocked: the question is on the screen, and Chat says so.
    chatAnswer = {...chatAnswer, status: "blocked", reply: undefined};
    await wait(2600);
    await until(() => $(".waits"), "the note that the agent waits");
    await click(".waits");
    await until(() => $("#screen"), "the terminal from the note");
    check($(".modes .terminalMode input").checked, "the note did not switch to Terminal");
    check(localStorage.getItem("agentMode") === "chat", "the note changed the tab you chose");

    // A harness whose logs the hub can not read.
    chatAnswer = {status: "working", unsupported: true, messages: []};
    await click(".modes .chatMode");
    check(localStorage.getItem("agentMode") === "chat", "the tab is not kept");
    await until(() => $("#messages .placeholder")?.textContent.includes("can’t read this agent’s messages"), "the unsupported note");
    check(!$(".typing"), "working dots without messages");
    await click("#messages .placeholder button");
    await until(() => $("#screen"), "the terminal from the unsupported note");

    // Opened again, the page shows the tab you chose last, also after a
    // note opened Terminal.
    chatAnswer = {status: "working", messages: [{from: "agent", text: "On it."}]};
    check(localStorage.getItem("agentMode") === "chat", "the unsupported note changed the tab you chose");
    location.hash = "";
    await until(() => !$("#agentView"), "the dashboard");
    location.hash = agent;
    await until(() => $("#messages .bubble.agent")?.textContent === "On it.", "Chat when opened again");
    check($(".typing"), "no working dots");

    // A machine with an older Hagos has no GET messages: Chat says so, and
    // the agent is not taken for stopped.
    const sub = () => $("#agentView .sub").textContent;
    chatFail = {status: 404, text: "404 page not found\n"};
    await until(() => $("#messages .placeholder")?.textContent.includes("run hagos machine sync vm-1 on the Mac"), "the older Hagos note");
    check(!sub().includes("stopped") && !$("#msg").disabled && !$("#note") && !$(".typing"), "an older machine made the agent look stopped: " + sub());
    chatFail = {status: 405, text: "Method Not Allowed"};
    await wait(2600);
    await until(() => $("#messages .placeholder")?.textContent.includes("Method Not Allowed"), "the note for a 405");
    check(!sub().includes("stopped"), "a 405 made the agent look stopped");

    // The hub's own 404 for an agent that is gone stops it.
    chatFail = {status: 404, text: "that agent is gone\n"};
    await wait(2600);
    await until(() => sub() === "This agent has stopped." && $("#msg").disabled, "a gone agent stopped");
`+mobileEnd, "--window-size=390,844")
}

// Codex's progress is live until there's a final answer. It can still
// be read afterwards, including when there are enough updates to scroll.
func TestChatProgress(t *testing.T) {
	testMobilePage(t, mobileStub+chatStub, mobileHelpers+`
    localStorage.setItem("agentMode", "chat");
    const updates = [
      {from: "you", text: "Fix it"},
      {from: "agent", progress: true, text: "Looking."},
      {from: "agent", progress: true, text: "Testing. ".repeat(300)},
    ];
    chatAnswer = {status: "working", messages: updates};
    location.hash = "#a/" + encodeURIComponent("w1:p1@mac");
    await until(() => $("#messages .typing"), "progress in Chat");
    const thread = $("#messages .thread");
    check(thread.querySelectorAll(":scope > .bubble").length === 3 && !thread.querySelector("details"), "hid live updates");

    chatAnswer = {status: "done", messages: [...updates, {from: "agent", text: "Fixed."}]};
    await until(() => $("#messages summary"), "the progress summary");
    const details = thread.querySelector("details");
    check(!details.open && details.querySelector("summary").textContent === "2 progress updates", "updates not folded");
    check(thread.lastElementChild.textContent === "Fixed.", "missing answer");
    await click("#messages summary");
    await until(() => details.open && $("#latest"), "expanded updates");
    check(details.querySelector(".bubble").textContent === "Looking.", "missing progress");
    check($("#messages").scrollTop < 40, "expanding jumped to the bottom");
    await click("#messages summary");
    await until(() => !details.open && !$("#latest"), "back at the answer");
`+mobileEnd, "--window-size=390,844")
}
