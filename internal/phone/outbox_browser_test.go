package phone

import "testing"

// outboxStub is a hub whose answers to POST prompt the test gives, one by one,
// and whose log the test writes.
const outboxStub = `<script>
const open = "w1:p1@mac";
agent.status = "working";
let log = {status: "working", messages: [
  {from: "you", text: "ship it", at: "2026-01-02T10:00:00Z"},
  {from: "agent", text: "A long answer. ".repeat(400), at: "2026-01-02T10:01:00Z"},
]};
// The requests, with answer(status, text) for each. down: no answer at all.
const prompts = [];
let clock = 0;
const realNow = Date.now;
Date.now = () => realNow() + clock;
const stubFetch = window.fetch;
window.fetch = async (path, opts) => {
  if (path.endsWith("/messages")) return new Response(JSON.stringify(log));
  if (path.endsWith("/prompt")) {
    const body = JSON.parse(opts.body);
    return new Promise((resolve, reject) => prompts.push({path, body,
      answer: (status = 200, text = '{"ok":"sent"}') => resolve(new Response(text, {status})),
      down: () => reject(new TypeError("Load failed"))}));
  }
  return stubFetch(path, opts);
};
localStorage.setItem("agentMode", "chat");
</script>`

const outboxHelpers = mobileHelpers + `
    const list = () => [...document.querySelectorAll("#messages .bubble.you")];
    const bubble = text => list().filter(b => b.querySelector(".text")?.textContent === text);
    const sign = b => b.querySelector(".onItsWay")?.getAttribute("aria-label") ?? "";
    const poll = () => window.dispatchEvent(new Event("online"));
    const add = (...messages) => { log = {...log, messages: [...log.messages, ...messages]}; poll(); };
    const you = (text, more) => ({from: "you", text, at: new Date(Date.now()).toISOString(), ...more});
    const saved = () => Object.keys(localStorage).filter(k => k.startsWith("sent:")).length;
    const write = async text => { await input("#msg", text); $("#reply").requestSubmit(); await Promise.resolve(); };
    const openChat = async () => {
      location.hash = "#a/" + encodeURIComponent(open);
      await until(() => $("#messages .bubble") && $("#msg") && !$("#msg").disabled && $("#msgPick:not(:disabled)"), "the chat");
    };
`

// What you send shows at once, and the log's own message takes its place: the
// same element, once, also with another text and with the same text twice.
func TestOutboxShowsAtOnce(t *testing.T) {
	testMobilePage(t, mobileStub+outboxStub, outboxHelpers+`
    await openChat();
    const m = $("#messages");
    m.scrollTop = 0;
    m.dispatchEvent(new Event("scroll"));
    await until(() => $(".latest"), "scrolled up");

    // At once: the bubble, an empty box that keeps the focus, and the end.
    $("#msg").focus();
    await write("Fix  the\nlogin");
    const first = bubble("Fix the login")[0];
    check(first && !$("#msg").value && document.activeElement === $("#msg"), "not there at once: " + list().map(b => b.textContent));
    check(sign(first) === "Sending" && getComputedStyle(first).animationName === "none", "its sign: " + sign(first));
    await until(() => m.scrollHeight - m.scrollTop - m.clientHeight < 2, "the end of the chat");
    check(prompts.length === 1 && prompts[0].body.text === "Fix  the\nlogin", "sent " + JSON.stringify(prompts));
    check(saved() === 1 && !localStorage.getItem("draft:" + open), "not kept on the phone");

    // The next one is there too, and waits for its turn. A second Enter at
    // once sends nothing more.
    await input("#msg", "ship it");
    $("#reply").requestSubmit();
    $("#reply").requestSubmit();
    await wait(30);
    check(bubble("ship it").length === 2 && prompts.length === 1, "the second: " + prompts.length);
    prompts[0].answer();
    await until(() => prompts.length === 2, "the turn of the second");
    check(sign(first) === "Sent. The agent has not read it yet", "sign after the answer: " + sign(first));

    // The log can have it before the hub answers. "ship it" was there before.
    const [old, second] = bubble("ship it");
    const height = m.scrollHeight;
    add(you("Fix the login"));
    await until(() => !sign(first), "the log's first");
    check(first.isConnected && bubble("Fix the login").length === 1 && m.scrollHeight === height, "it moved, or shows twice");
    check(sign(second) === "Sending" && !sign(old), "took an old message for the new one");
    add(you("ship it"));
    await until(() => !sign(second), "the log's second");
    check(second.isConnected && bubble("ship it").length === 2 && saved() === 0, "the second shows twice");
    prompts[1].answer(500, "too late");
    await wait(50);
    check(!$(".notSent"), "a late error on a message the log has");

    // The same text twice is two messages.
    await write("again");
    prompts[2].answer();
    await write("again");
    await until(() => prompts.length === 4, "the same again");
    prompts[3].answer();
    add(you("again"));
    await until(() => bubble("again").filter(sign).length === 1, "one of the two");
    check(bubble("again").length === 2, "same text: " + bubble("again").length);

    // An agent at work can read more of them as one, and add a note.
    await write("and the logout");
    await until(() => prompts.length === 5, "one more");
    prompts[4].answer();
    clock += 10 * 60e3;
    poll();
    await wait(100);
    check(bubble("and the logout").length === 1 && !$(".notSent"), "a busy agent's message did not stay");
    add(you("again and the logout (a note)"));
    await until(() => !$(".onItsWay"), "both in one");
    check(!bubble("and the logout").length && saved() === 0, "left over: " + list().map(b => b.textContent).join("|"));

    // Ship it is a bubble too, and a double tap sends one.
    await until(() => !$("#shipIt").disabled, "Ship it");
    $("#shipIt").click();
    $("#shipIt").click();
    await wait(30);
    check(bubble("ship it").length === 3 && prompts[5].body.action === true && $("#shipIt").disabled, "Ship it");
    check(prompts.length === 6, "Ship it went twice");

    // Leave, and come back.
    await click('#agentView [aria-label="Back"]');
    await until(() => !$("#agentView"), "the list");
    await openChat();
    check(sign(bubble("ship it")[2]) === "Sending" && prompts.length === 6, "gone after coming back");
    prompts[5].answer();
    await until(() => sign(bubble("ship it")[2]).startsWith("Sent"), "the hub's answer after coming back");
`+mobileEnd, "--window-size=390,844")
}

// Photos show from the phone, and stay when the hub has them.
func TestOutboxPhotos(t *testing.T) {
	testMobilePage(t, mobileStub+outboxStub, outboxHelpers+`
    await openChat();
    const canvas = document.createElement("canvas");
    canvas.width = 3; canvas.height = 2;
    const bytes = Uint8Array.from(atob(canvas.toDataURL().split(",")[1]), c => c.charCodeAt(0));
    const boxed = () => document.querySelectorAll("#msgPhotos button").length;
    const paste = async (want = 1, reading = () => {}) => {
      const clip = new DataTransfer();
      clip.items.add(new File([bytes], "a.png", {type: "image/png"}));
      $("#msg").dispatchEvent(new ClipboardEvent("paste", {clipboardData: clip, bubbles: true, cancelable: true}));
      await reading();
      // Chrome's clock here runs ahead of the work on the photo. A request to
      // the server takes real time.
      for (let i = 0; i < 3000 && boxed() < want; i++) {
        await new Promise(done => {
          const real = new XMLHttpRequest();
          real.onloadend = done;
          real.open("GET", "/analytics.js");
          real.send();
        });
      }
      check(boxed() === want, "photos in the box: " + boxed());
    };

    // Only a photo.
    await paste();
    $("#reply").requestSubmit();
    await Promise.resolve();
    const img = $("#messages .bubble.mine img");
    check(img?.src.startsWith("data:image/jpeg") && !$("#msgPhotos"), "the photo is not there at once");
    check(prompts[0].body.photos.length === 1 && prompts[0].body.text === "", "sent " + JSON.stringify(prompts[0].body).slice(0, 80));
    prompts[0].answer();
    add(you("", {shots: ["photo-1.jpg"]}));
    await until(() => !$(".onItsWay"), "the photo in the log");
    check(img.isConnected && img.src.startsWith("data:") && document.querySelectorAll("#messages img").length === 1, "the photo loads again, or shows twice");

    // With text, and a hub that lost the file: its note stays in the text.
    await paste();
    await write("Look");
    prompts[1].answer(503, "Try later");
    await until(() => $(".notSent"), "refused");
    await click(".editSend");
    check($("#msg").value === "Look" && $("#msgPhotos button") && !$(".notSent") && saved() === 0, "Edit lost something");
    $("#reply").requestSubmit();
    await until(() => prompts.length === 3, "sent again");
    check(prompts[2].body.photos.length === 1, "the photo did not go along");
    prompts[2].answer();
    add(you("Look (Photo from the phone, look at it: .hagos/uploads/photo-2.jpg)"));
    await until(() => !$(".onItsWay"), "the text with a note");
    check(list().length === 3, "shows twice: " + list().map(b => b.textContent));

    // Edit while the box still reads another photo keeps both.
    await paste();
    await write("Both");
    prompts[3].answer(503, "Try later");
    await until(() => $(".notSent"), "refused again");
    const decode = HTMLImageElement.prototype.decode;
    let go;
    HTMLImageElement.prototype.decode = function () {
      return new Promise(done => { go = done; }).then(() => decode.call(this));
    };
    await paste(2, async () => {
      await until(() => go, "the box to read it");
      await click(".editSend");
      check(boxed() === 1 && $("#msg").value === "Both", "Edit gave back " + boxed());
      go();
    });
`+mobileEnd, "--window-size=390,844")
}

// A message that failed says why on its bubble. It goes again only when you
// say so, and not when the log turns out to have it.
func TestOutboxFails(t *testing.T) {
	testMobilePage(t, mobileStub+outboxStub, outboxHelpers+`
    await openChat();

    // Refused.
    await write("one");
    prompts[0].answer(502, "herdr <b>is</b> down");
    await until(() => $(".notSent"), "the refusal");
    check($(".notSent p").textContent === "Not sent: herdr <b>is</b> down" && !$("#msg").value && !$(".onItsWay"), "why: " + $(".notSent").textContent);
    check($(".retrySend").getBoundingClientRect().height >= 44, "a small button");
    await click(".retrySend");
    check(prompts.length === 2 && prompts[1].body.text === "one" && !$(".notSent") && sign(bubble("one")[0]) === "Sending", "try again");

    // No answer: it may be there. Nothing goes again by itself.
    prompts[1].down();
    await until(() => $(".notSent"), "no answer");
    check($(".notSent p").textContent === "Can’t reach your Mac. It may have gone through.", "why: " + $(".notSent p").textContent);
    add(you("one more thing, from the desk"));
    await wait(6000);
    check(prompts.length === 2 && saved() === 1 && $(".notSent"), "sent again by itself, or lost");
    add(you("one"));
    await until(() => !$(".notSent"), "it went through after all");
    check(bubble("one").length === 1 && saved() === 0, "shows twice");

    // Written again in place of Try again: the log's one is the new one.
    await write("two");
    prompts[2].answer(500, "no");
    await until(() => $(".notSent"), "failed");
    await write("two");
    prompts[3].answer();
    add(you("two"));
    await until(() => !$(".onItsWay"), "the new one");
    check($(".notSent") && bubble("two").length === 2, "took the failed one");

    // Edit adds to what is in the box.
    await input("#msg", "three");
    await click(".editSend");
    check($("#msg").value === "three\ntwo" && document.activeElement === $("#msg") && !$(".notSent"), "edit: " + $("#msg").value);
    await input("#msg", "");

    // The agent has nothing to do, and still it is not in the log.
    await write("four");
    prompts[4].answer();
    await until(() => sign(bubble("four")[0]).startsWith("Sent"), "the hub to have it");
    log = {...log, status: "idle"};
    poll();
    await wait(100);
    check(sign(bubble("four")[0]).startsWith("Sent"), "gave up at once");
    clock += 21e3;
    poll();
    await until(() => $(".notSent")?.textContent.includes("not in the agent’s log"), "not read");
    await click(".editSend");
    await input("#msg", "");

    // The log never has a slash command.
    await write("/compact now");
    prompts[5].answer();
    poll();
    await wait(100);
    check(bubble("/compact now").length === 1, "no slash command");
    add({from: "agent", text: "Compacted."});
    await until(() => !bubble("/compact now").length, "the slash command to go");
    check(!$(".notSent") && saved() === 0, "a slash command failed");

    // An answer to the agent's question is not always in its log. It goes when
    // the agent writes on, and does not fail when the agent is done.
    log = {...log, status: "blocked"};
    poll();
    await until(() => $("#msg").placeholder === "Answer…", "the question");
    await write("2");
    prompts[6].answer();
    await until(() => sign(bubble("2")[0]).startsWith("Sent"), "the hub to have the answer");
    log = {...log, status: "working"};
    add({from: "agent", text: "OK, the second one."});
    await until(() => !bubble("2").length, "the answer to go");
    log = {...log, status: "blocked"};
    poll();
    await until(() => $("#msg").placeholder === "Answer…", "another question");
    await write("yes");
    prompts[7].answer();
    await until(() => sign(bubble("yes")[0]).startsWith("Sent"), "the hub to have the other answer");
    log = {...log, status: "idle"};
    poll();
    await wait(100);
    clock += 21e3;
    poll();
    await until(() => !bubble("yes").length, "the other answer to go");
    check(!$(".notSent") && saved() === 0, "an answer failed");

    // Try again has a new time, so a day-old one is not dropped after it.
    await write("later");
    prompts[8].answer(503, "Try later");
    await until(() => $(".notSent"), "refused");
    clock += 25 * 3600e3;
    await click(".retrySend");
    prompts[9].answer();
    await until(() => sign(bubble("later")[0]).startsWith("Sent"), "the hub to have the old one");
    await write("newer");
    check(bubble("later").length === 1, "a new message dropped the old one");
    prompts[10].answer();
    add(you("later"), you("newer"));
    await until(() => !$(".onItsWay"), "both in the log");

    // In Terminal the box is empty at once, and a failed text comes back.
    await click(".modes .terminalMode");
    await write("five");
    check(!$("#msg").value, "the box is not empty");
    prompts[11].answer(503, "Try later");
    await until(() => $("#msg").value === "five" && document.body.textContent.includes("Try later"), "the text again");
    check(saved() === 0 && !$(".pollNote"), "also in the outbox");

    // Not over what you wrote since: then it waits in Chat.
    $("#reply").requestSubmit();
    await input("#msg", "six");
    prompts[12].answer(503, "Try later");
    await until(() => $(".pollNote")?.textContent === "1 message may not have come through. Show in Chat", "the note");
    check($("#msg").value === "six", "over what you wrote: " + $("#msg").value);
    await click(".pollNote");
    await until(() => $(".notSent") && bubble("five").length === 1, "it in Chat");

    // A harness Hagos can not read: only what is not with the agent yet.
    log = {status: "working", unsupported: true, messages: []};
    poll();
    await until(() => $("#messages .placeholder"), "unsupported");
    check(bubble("five").length === 1, "lost it");
    await click(".retrySend");
    prompts[13].answer();
    await until(() => !list().length, "sent");
`+mobileEnd, "--window-size=390,844")
}

// What was on its way when the app closed is there when it opens again. What
// is old, broken or another agent's is not.
func TestOutboxAfterClosing(t *testing.T) {
	const kept = `<script>
const put = (id, more) => localStorage.setItem("sent:" + id, JSON.stringify({id, pane: open, agent: "question",
  text: id, photoCount: 0, action: false, at: Date.now() - 5000, state: "sent", tried: true, before: [], looked: false, ...more}));
put("read");
put("unread");
put("waited", {state: "waiting", tried: false, at: Date.now() - 9000});
put("asked", {state: "sending"});
put("pictures", {state: "sending", photoCount: 2});
put("late", {state: "failed", why: "Not sent: no", at: Date.now() - 25 * 3600e3});
put("again", {state: "waiting", at: Date.now() - 7000});
put("old", {at: Date.now() - 25 * 3600e3});
put("other", {agent: "gone"});
localStorage.setItem("sent:broken", "{");
localStorage.setItem("sent:odd", JSON.stringify({at: Date.now(), id: 1}));
</script>`
	testMobilePage(t, mobileStub+outboxStub+kept, outboxHelpers+`
    log.messages.push(you("read"));
    await openChat();
    await until(() => bubble("unread").length, "what was kept");
    await until(() => !sign(bubble("read")[0]) && !localStorage.getItem("sent:read"), "the one the log has");
    check(bubble("read").length === 1 && sign(bubble("unread")[0]).startsWith("Sent"), "sent ones");

    const why = text => bubble(text)[0].querySelector(".notSent p").textContent;
    check(why("waited") === "Not sent: the app closed before it was its turn.", why("waited"));
    check(why("late") === "Not sent: no", why("late"));
    check(why("again").endsWith("It may have gone through."), why("again"));
    check(why("asked") === "The app closed before your Mac answered. It may have gone through.", why("asked"));
    check(why("pictures").endsWith("Its 2 photos are gone: add them again.") && !bubble("pictures")[0].querySelector(".retrySend"), why("pictures"));
    check(!bubble("old").length && !bubble("other").length, "old or another agent's");
    check(!["old", "broken", "odd"].some(id => localStorage.getItem("sent:" + id)), "kept rubbish");
    check(!prompts.length, "sent something by itself");

    // Terminal has no bubbles: the text is in the box.
    await click('#agentView [aria-label="Back"]');
    await until(() => !$("#agentView"), "the list");
    localStorage.setItem("agentMode", "terminal");
    location.hash = "#a/" + encodeURIComponent(open);
    await until(() => $("#screen") && $("#msg")?.value, "the box");
    check($("#msg").value === "late" && $(".pollNote").textContent.startsWith("4 messages may not have come through."), $("#msg").value + " " + $(".pollNote")?.textContent);
`+mobileEnd, "--window-size=390,844")
}

// Terminal has no bubbles, so what was surely not sent is in the box when the
// app opens there. What the agent can have, or has lost its photos, is not:
// the line above the box is about those. Nor is what another agent had here.
func TestOutboxInTheTerminalAfterClosing(t *testing.T) {
	const kept = `<script>
const put = (id, more) => localStorage.setItem("sent:" + id, JSON.stringify({id, pane: open, agent: "question",
  text: id, photoCount: 0, action: false, at: Date.now() - 5000, state: "failed", why: "Not sent: no", tried: true, before: [], looked: false, ...more}));
put("theirs", {agent: "gone", at: Date.now() - 9000});
put("maybe", {unsure: true, at: Date.now() - 8000});
put("asked", {state: "sending", at: Date.now() - 7000});
put("", {id: "picture", photoCount: 1, at: Date.now() - 6000});
put("surely");
localStorage.setItem("agentMode", "terminal");
location.hash = "#a/" + encodeURIComponent(open);
</script>`
	testMobilePage(t, mobileStub+outboxStub+kept, outboxHelpers+`
    await until(() => $("#screen") && $("#msg")?.value, "the box");
    check($("#msg").value === "surely", "in the box: " + $("#msg").value);
    await until(() => $(".pollNote")?.textContent.startsWith("3 messages may not have come through."), "the line");
    check(saved() === 4 && !prompts.length, "kept " + saved() + ", sent " + prompts.length);
`+mobileEnd, "--window-size=390,844")
}
