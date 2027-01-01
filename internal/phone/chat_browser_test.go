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
	t.Parallel()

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
	t.Parallel()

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
    await until(() => details.open && $(latest), "expanded updates");
    check(details.querySelector(".bubble").textContent === "Looking.", "missing progress");
    check($("#messages").scrollTop < 40, "expanding jumped to the bottom");
    await click("#messages summary");
    // Chrome draws almost no frames here, so nothing says that the messages
    // got shorter. A new message does.
    chatAnswer = {...chatAnswer, messages: [...chatAnswer.messages, {from: "agent", text: "Pushed."}]};
    await until(() => !details.open && thread.textContent.includes("Pushed.") && !$(latest), "back at the answer");
`+mobileEnd, "--window-size=390,844")
}

// Prompts Hagos wrote are cards, and the task is your bubble with Hagos'
// notes folded. What a card holds stays inert, and a kind the app does not
// know is a plain bubble.
func TestChatCards(t *testing.T) {
	t.Parallel()

	testMobilePage(t, mobileStub+chatStub, mobileHelpers+`
    localStorage.setItem("agentMode", "chat");
    const pr = "https://github.com/you/myapp/pull/412";
    chatAnswer = {status: "working", messages: [
      {from: "you", text: "Fix **it**\n\nCommit messages must not", shots: ["a.png"], card: {kind: "task", text: "Fix **it**"}},
      {from: "agent", text: "Done."},
      {from: "you", text: "People left comments", card: {kind: "feedback", url: pr, base: "main", more: 2, items: [
        {title: "src/a.ts:3 <img src=x onerror=window.pwned=1>", text: "Why twice? ".repeat(60), url: "javascript:window.pwned=2"},
        {title: "Comment by @bob", text: "short", url: pr + "#issuecomment-1"},
        null, "x", {title: {t: 1}, text: 7},
      ]}},
      {from: "you", text: "A reviewer looked", card: {kind: "review", items: [{title: "Off by one", severity: "high", where: "a.go:1"}]}},
      {from: "you", text: "from a newer Hagos", card: {kind: "constructor"}},
      {from: "you", text: "odd", card: "x"},
      {from: "you", text: "Only notes", shots: ["b.png"], card: {kind: "task"}},
      {from: "agent", text: "not a card", card: {kind: "review"}},
    ]};
    location.hash = "#a/" + encodeURIComponent("w1:p1@mac");
    await until(() => $(".promptCard"), "cards");

    const task = $(".bubble.you");
    check(task.querySelector(".text").textContent === "Fix it" && task.querySelector(".shots img"), "task: " + task.innerHTML);
    const notes = task.querySelector("details");
    check(!notes.open && notes.textContent === "Instructions from HagosCommit messages must not", "notes: " + notes.textContent);

    const cards = [...document.querySelectorAll(".promptCard")];
    check(cards.map(c => c.querySelector("h3").textContent).join() === "5 PR comments and merge conflicts with main · #412,1 review finding", "titles: " + cards.map(c => c.querySelector("h3").textContent));
    const links = [...cards[0].querySelectorAll("a")].map(a => a.getAttribute("href"));
    check(links.join() === pr + "," + pr + "#issuecomment-1", "links: " + links);
    check(cards[0].querySelector("h4").textContent.includes("<img src=x"), "a title is not text");
    check(cards[0].querySelector("li.cut").textContent === "2 more are not shown.", "no count of the rest");
    check(cards[0].querySelector("details").textContent.endsWith("People left comments"), "no instructions");
    check(cards[1].querySelector(".severity.high") && cards[1].querySelector(".where").textContent === "a.go:1", "finding: " + cards[1].innerHTML);
    check(window.pwned === undefined && !$("#messages [onerror]"), "pwned " + window.pwned);

    // A long comment opens in place.
    check(cards[0].querySelectorAll("li button").length === 1, "which comments fold");
    await click(".promptCard li button");
    check(!cards[0].querySelector(".short") && cards[0].querySelector("li button").textContent === "Show less", "not all of the comment");

    // Work with only photos: the notes are not your words.
    const photo = document.querySelectorAll(".bubble.you")[3];
    check(photo.querySelector(".shots img") && photo.querySelector("details").textContent === "Instructions from HagosOnly notes", "only photos: " + photo.innerHTML);

    const plain = [...document.querySelectorAll(".bubble > .text")].map(b => b.textContent);
    check(plain.join() === "Fix it,Done.,from a newer Hagos,odd,not a card", "bubbles: " + plain);
`+mobileEnd, "--window-size=390,844")
}

// A picture or video that fails to load gives way to its name, with a link when
// it is on the web. One from another repo can be public, so you can load it from
// the web.
func TestChatBrokenMedia(t *testing.T) {
	t.Parallel()

	testMobilePage(t, mobileStub+chatStub+`<script>
const chatFetch = window.fetch;
window.fetch = async (path, opts) => path.includes("/media?") ? new Response(new Blob(["x"], {type: "video/mp4"})) : chatFetch(path, opts);
</script>`, mobileHelpers+`
    localStorage.setItem("agentMode", "chat");
    const asset = "https://github.com/user-attachments/assets/";
    chatAnswer = {status: "idle", messages: [
      {from: "agent", text: "![the page](" + asset + "0a1b)"},
      {from: "agent", text: "![shot](.hagos/shot.png)"},
      {from: "agent", text: "![logo](https://github.com/o/r/blob/main/logo.png)"},
      {from: "agent", text: asset + "beef"},
    ]};
    location.hash = "#a/" + encodeURIComponent("w1:p1@mac");
    await until(() => document.querySelectorAll(".bubble").length === 4, "the messages");
    const [page, shot, logo, video] = document.querySelectorAll(".bubble");

    await untilReal(() => page.querySelector(".noMedia"), "a note for the attachment");
    check(!page.querySelector("img") && page.querySelector(".noMedia a").href === asset + "0a1b" && page.textContent.includes("the page"), "attachment: " + page.innerHTML);
    await untilReal(() => shot.querySelector(".noMedia"), "a note for the file");
    check(!shot.querySelector("img,a") && shot.textContent.includes("shot"), "file: " + shot.innerHTML);
    await until(() => logo.querySelector(".showMedia")?.textContent === "Show logo from github.com", "the choice to load it from the web");

    video.querySelector(".showMedia").click();
    await untilReal(() => video.querySelector(".noMedia a")?.href === asset + "beef", "a note for a video that can not play");
    check(!video.querySelector("video"), "video: " + video.innerHTML);
`+mobileEnd, "--window-size=390,844")
}

// Pictures, video, tables and links in a message. What is on another site
// waits for a tap, so a message can not tell that site anything by itself.
func TestChatMedia(t *testing.T) {
	t.Parallel()

	testMobilePage(t, mobileStub+chatStub+`<script>
// No picture or video here is a real one. The page takes one that fails away,
// now and then before the test has looked. So it does not hear about it.
window.addEventListener("error", e => {
  if (e.target instanceof HTMLImageElement || e.target instanceof HTMLMediaElement) e.stopImmediatePropagation();
}, true);
const fetched = [];
const chatFetch = window.fetch;
window.fetch = async (path, opts) => {
  if (!path.includes("/media?")) return chatFetch(path, opts);
  fetched.push(path);
  return path.includes("dead") ? new Response("gone", {status: 502}) : new Response(new Blob(["x"], {type: "video/mp4"}));
};
</script>`, mobileHelpers+`
    localStorage.setItem("agentMode", "chat");
    const asset = "https://github.com/user-attachments/assets/";
    const hub = src => "api/agents/w1%3Ap1%40mac/media?src=" + encodeURIComponent(src);
    chatAnswer = {status: "idle", messages: [
      {from: "agent", text: "Look: ![the page](" + asset + "0a1b) and\n<img width=\"9\" alt=\"b\" src=\"" + asset + "0c\" />\n![shot](.hagos/shot.png)"},
      {from: "agent", text: "![x](https://evil.test/x.png?secret) ![js](javascript:window.pwned=1) ![d](data:text/html,x.png) [docs](https://ok.dev/a) [bad](javascript:window.pwned=2)"},
      {from: "agent", text: asset + "beef\n" + asset + "dead"},
      {from: "agent", text: "![c](https://camo.githubusercontent.com/0a/1b) ![r](https://raw.githubusercontent.com/x) ![u](https://user-images.githubusercontent.com/1/2.png) ![v](https://github.com/o/dead/blob/main/v.mp4)"},
      {from: "agent", text: "Before\n| A | B |\n|---|:-:|\n| **1** | a\\|b |\n| <img src=x onerror=window.pwned=3> |\nAfter | not | a table"},
      {from: "agent", text: "`+"```"+`\n| A |\n|---|\n![x](a.png)\n`+"```"+`"},
    ]};
    location.hash = "#a/" + encodeURIComponent("w1:p1@mac");
    await until(() => $("#messages table"), "a table");
    const [pics, others, files, hosts, table, code] = document.querySelectorAll(".bubble");

    // Before anything loads or fails.
    const srcs = html => [...html.matchAll(/<img[^>]* src="([^"]*)"/g)].map(m => m[1]);
    check(srcs(pics.innerHTML).join() === [asset + "0a1b", asset + "0c", ".hagos/shot.png"].map(hub).join(), "pictures: " + pics.innerHTML);
    check(srcs(hosts.innerHTML).join() === "https://user-images.githubusercontent.com/1/2.png", "GitHub hosts: " + hosts.innerHTML);
    check(!others.querySelector("img") && others.querySelector(".showMedia").textContent === "Show x from evil.test", "another site: " + others.innerHTML);
    check([...others.querySelectorAll("a")].map(a => a.href + a.textContent).join() === "https://ok.dev/adocs", "links: " + others.innerHTML);
    check(others.textContent.includes("![js](javascript:window.pwned=1)") && others.textContent.includes("[bad](javascript:"), "a bad link is not text: " + others.textContent);
    await click(".bubble .showMedia");
    await until(() => !others.querySelector(".showMedia"), "the picture after a tap");

    // GitHub gets pictures on camo from any site: they wait too.
    const names = () => [...hosts.querySelectorAll(".showMedia")].map(b => b.textContent).join();
    check(names() === "Show c from camo.githubusercontent.com,Show r from raw.githubusercontent.com,Show v", "waiting: " + names());

    check(!fetched.length, "an attachment loaded without a tap");
    const [video, dead] = files.querySelectorAll(".showMedia");
    video.click();
    dead.click();
    await untilReal(() => files.querySelector("video") && files.querySelector(".noMedia"), "a video, and a note for the one that is gone");
    check(files.querySelector("video").src.startsWith("blob:") && files.querySelector(".noMedia a").href === asset + "dead", "files: " + files.innerHTML);
    check(fetched.join() === hub(asset + "beef") + "," + hub(asset + "dead"), "fetched: " + fetched);

    // A video in a repo the hub does not fetch from can still be public.
    hosts.querySelectorAll(".showMedia")[2].click();
    await until(() => names().endsWith("Show v from github.com"), "the choice to load it from the web");
    hosts.querySelectorAll(".showMedia")[2].click();
    await until(() => hosts.querySelector("video, .noMedia"), "the video from the web");

    check([...table.querySelectorAll("th,td")].map(c => c.textContent).join() === "A,B,1,a|b,<img src=x onerror=window.pwned=3>,", "cells: " + table.innerHTML);
    check(table.querySelector("td strong") && table.textContent.startsWith("Before") && table.textContent.endsWith("After | not | a table"), "around the table: " + table.textContent);
    check(code.querySelector("pre code").textContent === "| A |\n|---|\n![x](a.png)" && !code.querySelector("table,img,.media"), "code: " + code.innerHTML);
    check(window.pwned === undefined, "pwned " + window.pwned);
`+mobileEnd, "--window-size=390,844")
}
