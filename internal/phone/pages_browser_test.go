package phone

import (
	"strings"
	"testing"
)

// longStub has pages long enough to scroll, and a terminal that gets a line
// more each time it is read. The iOS app answers hello with the features in
// FEATURES.
const longStub = mobileStub + `<script>
let reads = 0;
failReply = false;
state.agents = Array.from({length: 30}, (_, i) => ({name: "agent-" + i, repo: "other", pane: "w" + i + ":p1", status: "idle", pr: "https://example.com", prNumber: i + 1}));
window.webkit = {messageHandlers: {hagos: {postMessage: async () => ({version: 1, features: FEATURES, visible: true, hub: {name: "work"}})}}};
const fetchShort = window.fetch;
window.fetch = async (path, opts) => {
  const answer = body => new Response(JSON.stringify(body));
  if (path.endsWith("/screen")) {
    reads++;
    return answer({lines: Array.from({length: 100 + reads}, (_, i) => ({runs: [{t: "line " + i}]}))});
  }
  if (path.endsWith("/pr")) {
    const cells = "<td>cell</td>".repeat(40);
    return answer({title: "Review", number: 1, html: '<p><a href="#end">Go</a></p>' + "<markdown-accessiblity-table><table><tbody><tr>" + cells + "</tr></tbody></table></markdown-accessiblity-table>" + "<p>Text</p>".repeat(80) + '<h2 id="user-content-end">End</h2>' + "<p>Text</p>".repeat(80)});
  }
  return fetchShort(path, opts);
};
</script>`

func longPages(features string) string {
	return strings.Replace(longStub, "FEATURES", features, 1)
}

// The iOS app sends the taps on the status bar. An older app does not know
// them, and then the page must not say yes for it.
func TestStatusBarTap(t *testing.T) {
	const tap = `
    const tap = () => dispatchEvent(new CustomEvent("hagos-shell", {detail: {scrollToTop: true}}));
    await until(() => $(".agent"), "agents");
    $("#home").scrollTop = 500;
    check($("#home").scrollTop === 500, "the dashboard does not scroll");
`

	t.Run("new app", func(t *testing.T) {
		testMobilePage(t, longPages(`["scroll-to-top", "visibility"]`), mobileHelpers+tap+`
    // Not under a sheet.
    await click(".composeShortcut");
    tap();
    await wait(50);
    check($("#home").scrollTop === 500, "scrolled the dashboard under a sheet");
    await click("#composeSheet .close");
    tap();
    await until(() => $("#home").scrollTop === 0, "the dashboard at its top");

    // Only the page that shows.
    $("#home").scrollTop = 500;
    await click(".agent");
    await until(() => $("#screen")?.scrollTop > 100, "a long terminal");
    tap();
    await until(() => $("#screen").scrollTop === 0, "the terminal at its top");
    await click('#aLink a[href$="/pr"]');
    await until(() => $("#prText")?.textContent.includes("Text"), "the PR");
    const view = $("#prView").parentElement;
    view.scrollTop = 400;
    check(view.scrollTop === 400, "the PR does not scroll");
    tap();
    await until(() => view.scrollTop === 0, "the PR at its top");
    check($("#home").scrollTop === 500, "scrolled the dashboard under the pages");

    // A link in the text goes to a heading, under the bar.
    $("#prText a").click();
    await until(() => view.scrollTop > 0, "the heading");
    const gap = $("#prText h2").getBoundingClientRect().top - $("#prView > header").getBoundingClientRect().bottom;
    check(gap >= 0 && gap < 30, "the heading is " + gap + "px from the bar");
`+mobileEnd, "--window-size=390,844", "--force-prefers-reduced-motion")
	})

	t.Run("older app", func(t *testing.T) {
		testMobilePage(t, longPages(`["visibility"]`), mobileHelpers+tap+`
    tap();
    await wait(100);
    check($("#home").scrollTop === 500, "a tap without the feature scrolled the page");
`+mobileEnd, "--window-size=390,844", "--force-prefers-reduced-motion")
	})
}

// The terminal follows new lines until you scroll up, and again when you send
// a reply.
func TestTerminalStaysWhereYouRead(t *testing.T) {
	testMobilePage(t, longPages(`[]`), mobileHelpers+`
    const atEnd = () => $("#screen").scrollHeight - $("#screen").scrollTop - $("#screen").clientHeight < 2;
    const readAgain = async () => { const n = reads; for (let i = 0; i < 3 && reads === n; i++) await until(() => reads > n, "a read").catch(() => {}); await wait(50); };
    await click(".agent");
    await until(() => $("#screen")?.textContent.includes("line 99") && atEnd(), "the end of the terminal");
    await readAgain();
    check(atEnd() && !$(".latest"), "did not follow a new line");

    $("#screen").scrollTop = 300;
    await until(() => $(".latest"), "Latest");
    await readAgain();
    check($("#screen").scrollTop === 300, "a new line moved what you read");
    await click(".latest");
    await until(() => atEnd() && !$(".latest"), "the end after Latest");

    $("#screen").scrollTop = 200;
    await until(() => $(".latest"), "Latest again");
    await input("#msg", "go on");
    $("#reply").requestSubmit();
    await until(() => atEnd() && !$(".latest"), "the end after a reply");
`+mobileEnd, "--window-size=390,844", "--force-prefers-reduced-motion")
}

// In the apps a swipe back starts anywhere on the page, but not in what
// scrolls sideways, like a wide table.
func TestSwipeFromTheMiddle(t *testing.T) {
	testMobilePage(t, longPages(`[]`), mobileHelpers+`
    Element.prototype.setPointerCapture = () => {};
    const swipe = async (el) => {
      const pointer = (type, clientX) => el.dispatchEvent(new PointerEvent(type, {
        pointerType: "touch", isPrimary: true, pointerId: 1, clientX, clientY: 400, bubbles: true, cancelable: true,
      }));
      pointer("pointerdown", 100);
      for (const x of [115, 200, 330]) { pointer("pointermove", x); await wait(20); }
      pointer("pointerup", 330);
      await wait(100);
    };
    const hash = "#a/" + encodeURIComponent("w0:p1");
    await click(".agent");
    await click('#aLink a[href$="/pr"]');
    await until(() => $("#prText td"), "the PR");

    const table = $("#prText markdown-accessiblity-table");
    check(table.scrollWidth > table.clientWidth, "the table does not scroll sideways");
    table.scrollLeft = 100;
    await swipe(table.querySelector("td"));
    check($("#prView") && location.hash === hash + "/pr", "a swipe in a table left the page");

    await swipe($("#prText p"));
    await until(() => !$("#prView") && location.hash === hash, "a swipe on the text to go back");
`+mobileEnd, "--window-size=390,844", "--force-prefers-reduced-motion")
}

// A page that was open when the app was updated has the old kind of history.
// Back goes to the dashboard, and from a PR to its agent.
func TestBackWithOldHistory(t *testing.T) {
	const old = `<script>
history.replaceState({parent: "#issues", ancestors: ["", "#issues"]}, "", "#a/" + encodeURIComponent("w1:p1") + "/pr");
</script>`
	testMobilePage(t, longPages(`[]`)+old, mobileHelpers+`
    await click('#prView [aria-label="Back"]');
    await until(() => !$("#prView") && location.hash === "#a/w1%3Ap1", "the agent of the PR");
    await click('#agentView [aria-label="Back"]');
    await until(() => !location.hash && !$("#agentView"), "the dashboard");
`+mobileEnd, "--window-size=390,844", "--force-prefers-reduced-motion")
}
