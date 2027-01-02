package phone

import "testing"

// diffStub is a hub with an agent that changed some files, and a review.
const diffStub = mobileStub + `<script>
Object.assign(agent, {repo: "app", status: "idle", machine: "mac"});
state.agents = [agent];
const patch = (path, body) => "diff --git a/" + path + " b/" + path + "\nindex 1111111..2222222 100644\n--- a/" + path + "\n+++ b/" + path + "\n" + body;
const many = Array.from({length: 900}, (_, i) => "+line " + i + "\n").join("");
const diff = {
  name: "feat", base: "main",
  files: [
    {path: "src/<b>a.go", added: 2, deleted: 1, patch: patch("src/<b>a.go", "@@ -10,3 +10,4 @@ func a() {\n \tone()\n-\ttwo()\n+\t<i>two</i>()\n+\tthree()\n \tfour()\n")},
    {path: "gen.txt", added: 900, deleted: 0, patch: patch("gen.txt", "@@ -0,0 +1,900 @@\n" + many)},
    {path: "logo.png", added: 0, deleted: 0, binary: true},
    {path: "huge.sql", added: 90000, deleted: 0, tooBig: true},
    {path: "new.go", old: "old.go", added: 0, deleted: 0, patch: "diff --git a/old.go b/new.go\nsimilarity index 100%\nrename from old.go\nrename to new.go\n"},
  ],
  review: {findings: [
    {title: "Two is slow", severity: "high", where: "src/<b>a.go:11-40", text: "Use **three**.", path: "src/<b>a.go", line: 11, end: 40},
    {title: "No docs", where: "docs/x.md:1", path: "docs/x.md", line: 1},
  ]},
};
let diffAnswer = () => new Response(JSON.stringify(diff));
let diffReads = 0;
let refuse = "";
const fetchMobile = window.fetch;
window.fetch = async (path, opts) => {
  if (path.endsWith("/diff")) { diffReads++; return diffAnswer(); }
  if (path.endsWith("/comments")) {
    if (refuse) return new Response(refuse, {status: 409});
    mobilePosts.push([path, JSON.parse(opts.body)]);
    return new Response(JSON.stringify({message: "Sent 2 comments to codex in feat."}));
  }
  return fetchMobile(path, opts);
};
</script>`

const diffHelpers = mobileHelpers + `
    const shown = () => [...document.querySelectorAll("#diffView diffs-container")];
    const lines = () => shown().flatMap(c => [...c.shadowRoot.querySelectorAll("[data-line]")]);
    const line = text => lines().find(l => l.textContent.trimEnd() === text);
    const head = name => [...document.querySelectorAll(".fileHead")].find(h => h.querySelector(".path").textContent === name);
    const boxes = () => [...document.querySelectorAll("#diffView .note")].map(n => n.querySelector("textarea")?.value ?? n.querySelector(".written").textContent);
    // innerText: the text of this script is in the body too.
    const says = text => document.body.innerText.includes(text);
    // Longer than until: the page asks for the state every 4 s.
    const later = async (fn, what) => { for (let i = 0; i < 400; i++) { if (fn()) return; await wait(20); } throw new Error("Timed out waiting for " + what); };
    await until(() => $(".agent"), "agents");
`

func TestDiffPage(t *testing.T) {
	t.Parallel()

	testMobilePage(t, diffStub, diffHelpers+`
    // The library is loaded with the first diff, not with the app.
    check(!$('script[src="diff.js"]'), "diff.js is loaded before a diff is open");
    location.hash = "#a/" + encodeURIComponent(agent.pane);
    await click('#aLink a[href$="/diff"]');
    await until(() => line("\t<i>two</i>()"), "the lines");
    check($("#diffView .sub").textContent === "5 files+90902−1since main", "sums: " + $("#diffView .sub").textContent);
    check(head("src/<b>a.go") && !line("line 5") && head("gen.txt").ariaExpanded === "false", "a big file does not start closed");
    check(head("logo.png").textContent.includes("Binary") && head("huge.sql").textContent.includes("Too big to show") && head("new.go").textContent.includes("Moved"), "files with no lines");
    check(head("logo.png").disabled, "can open a file with no lines");

    // The findings: one on the last line it is about that is here, one on no line.
    const findings = [...document.querySelectorAll("#diffView .finding")];
    check(findings.length === 2, findings.length + " findings");
    const placed = findings.find(f => f.textContent.includes("Two is slow"));
    check(placed.closest("diffs-container") && placed.parentElement.slot.endsWith("additions-13"), "the finding is on " + placed.parentElement.slot);
    check(!findings.find(f => f.textContent.includes("No docs")).closest("diffs-container"), "a finding on another file is on a line");

    // A comment on a removed line and on an added one.
    line("\ttwo()").click();
    await until(() => document.activeElement?.ariaLabel === "Comment on line 11", "the box");
    check(!$("#sendNotes"), "can send an empty comment");
    await input("#diffView textarea", "Why gone?");
    line("\tthree()").click();
    await until(() => document.activeElement?.ariaLabel === "Comment on line 12", "the second box");
    check(boxes().join("|") === "Why gone?|", "boxes: " + boxes().join("|"));
    await input("#diffView textarea", "Rename\n<b>it</b>");
    check($("#sendNotes").textContent.includes("2 comments"), "count: " + $("#sendNotes").textContent);
    // An empty one goes when you leave it.
    line("\tfour()").click();
    await until(() => boxes().length === 3, "the third box");
    line("\tthree()").click();
    await until(() => boxes().length === 2, "the empty box to go");

    // They are still here when you come back, also when the lines moved.
    await click('#diffView [aria-label="Back"]');
    await until(() => !$("#diffView"), "the agent");
    diff.files[0].patch = diff.files[0].patch.replace("@@ -10,3 +10,4 @@ func a() {\n", "@@ -10,3 +10,5 @@ func a() {\n+\tzero()\n").replace("-\ttwo()\n", "");
    await click('#aLink a[href$="/diff"]');
    await until(() => line("\tzero()") && boxes().length === 2, "the comments after a change");
    const note = text => [...document.querySelectorAll("#diffView .note")].find(n => n.textContent.includes(text));
    check(note("Rename").parentElement.slot.endsWith("additions-13"), "the comment did not follow its line: " + note("Rename").parentElement.slot);
    check(note("Why gone?").textContent.includes("src/<b>a.go:11 is not in the diff any more"), "a comment whose line is gone: " + note("Why gone?").textContent);

    // The agent works: they wait, and the page says why.
    agent.status = "working";
    await later(() => $("#sendNotes .primary").disabled, "Send to wait");
    check($("#sendNotes").textContent.includes("The agent is working"), "no reason");
    const reads = diffReads;
    agent.status = "done";
    await later(() => !$("#sendNotes .primary").disabled && diffReads > reads, "a new diff when the agent is done");

    // The hub says no: nothing is lost.
    refuse = "codex is still working; send the comments again when it is done";
    await click("#sendNotes .primary");
    await until(() => says(refuse), "the reason");
    check(boxes().length === 2, "lost the comments");

    refuse = "";
    await click("#sendNotes .primary");
    await until(() => !boxes().length && !$("#sendNotes"), "the comments to go");
    check(says("Sent 2 comments to codex in feat."), "no message");
    const [path, sent] = mobilePosts.at(-1);
    check(path === "api/agents/" + encodeURIComponent(agent.pane) + "/comments", path);
    check(JSON.stringify(sent.comments) === JSON.stringify([
      {path: "src/<b>a.go", line: 11, old: true, code: "\ttwo()", text: "Why gone?"},
      {path: "src/<b>a.go", line: 13, old: false, code: "\tthree()", text: "Rename\n<b>it</b>"},
    ]), "sent " + JSON.stringify(sent));
    check(!Object.keys(localStorage).some(k => k.startsWith("notes:")), "the comments are still saved");

    // Open a file that starts closed, from the list of files.
    await click('[aria-label="Files"]');
    [...document.querySelectorAll(choice+" section button")].find(o => o.textContent.includes("gen.txt")).click();
    await until(() => line("line 5"), "the big file");
    check(lines().length < 400, "draws all lines at once: " + lines().length);
`+mobileEnd, "--window-size=390,844", "--force-prefers-reduced-motion")
}

// The library writes the lines as HTML. Text from the files must stay text,
// also after an update of the library: this page can control all agents.
// Keep all three files in view. At 390 px the long lines wrap and the
// library can skip drawing the third file below the fold.
func TestDiffPageBadText(t *testing.T) {
	t.Parallel()

	testMobilePage(t, diffStub+`<script>
const bad = "\"'><img src=x onerror=\"window.pwned=1\"></span></div></template><script>window.pwned=1<\/script>";
const badLine = "var s = '" + bad + "' // " + bad;
diff.files = [bad + ".js", bad + ".html", bad].map(path => (
  {path, old: bad, added: 1, deleted: 1, patch: patch(path, "@@ -1,2 +1,2 @@ " + bad + "\n " + badLine + "\n-old " + badLine + "\n+new " + badLine + "\n")}));
diff.base = bad;
diff.review.findings = [{title: bad, severity: bad, where: bad, text: bad, path: bad, line: 2}, {title: bad, where: bad, text: bad}];
</script>`, diffHelpers+`
    location.hash = "#a/" + encodeURIComponent(agent.pane) + "/diff";
    await until(() => lines().filter(l => l.textContent.trimEnd() === "new " + badLine).length === 3, "the lines as text");
    line("new " + badLine).click();
    await until(() => $("#diffView textarea"), "the box");
    await input("#diffView textarea", bad);
    await wait(200); // for an image to fail
    const roots = [document.querySelector("#diffView"), ...shown().map(c => c.shadowRoot)];
    check(!roots.some(r => r.querySelector("img, script")) && !window.pwned, "text from a file became HTML");
`+mobileEnd, "--window-size=390,1600", "--force-prefers-reduced-motion")
}

// The agent takes back what it did in some files, and changes another. The
// view still has the old ones when the new diff comes.
func TestDiffPageOtherFiles(t *testing.T) {
	t.Parallel()

	testMobilePage(t, diffStub, diffHelpers+`
    location.hash = "#a/" + encodeURIComponent(agent.pane) + "/diff";
    await until(() => line("\tthree()"), "the lines");
    diff.files = [{path: "other.go", added: 1, deleted: 0, patch: patch("other.go", "@@ -1,1 +1,2 @@\n package other\n+var x = 1\n")}];
    delete diff.review;
    await click('[aria-label="Refresh diff"]');
    await until(() => line("var x = 1") && document.querySelectorAll(".fileHead").length === 1, "the new diff");
    check(!line("\tthree()") && !$("#diffView .finding"), "the old files are still there");

    diff.files = [];
    await click('[aria-label="Refresh diff"]');
    await until(() => says("Nothing is changed yet."), "no changes");
    check(!$("#diffView diffs-container"), "a file is still there");
`+mobileEnd, "--window-size=390,844", "--force-prefers-reduced-motion")
}

func TestDiffPageFails(t *testing.T) {
	t.Parallel()

	testMobilePage(t, diffStub, diffHelpers+`
    // The hub got a new version while the page was open, so diff.js is of
    // another one.
    Object.defineProperty(window, "hagosDiff", {configurable: true, get: () => ({build: "old"}), set: () => {}});
    location.hash = "#a/" + encodeURIComponent(agent.pane) + "/diff";
    await until(() => says("Hagos has a new version. Reload the app."), "the version error");
    delete window.hagosDiff;
    await click("#diffView .failure button");
    await until(() => line("\tthree()") && !says("Hagos has a new version"), "the second try");

    // An older Hagos on the agent's machine has no diff.
    diffAnswer = () => new Response("404 page not found", {status: 404});
    await click('[aria-label="Refresh diff"]');
    await until(() => says("Update Hagos on mac to see the diff here."), "the reason");
    check(line("\tthree()"), "the last diff is gone");

    // The machine is off. That is no reason to update it.
    diffAnswer = () => new Response("mac is offline", {status: 404});
    await click('[aria-label="Refresh diff"]');
    await until(() => says("mac is offline") && !says("Update Hagos"), "that the machine is offline");
`+mobileEnd, "--window-size=390,844", "--force-prefers-reduced-motion")
}

// With room for it, the diff opens beside the agent. The PR takes its place,
// so one Close leaves both.
func TestDiffPageBeside(t *testing.T) {
	t.Parallel()

	testMobilePage(t, diffStub, diffHelpers+`
    const pages = () => [...document.querySelectorAll(".navigation .page")].filter(p => p.checkVisibility()).map(p => p.id).join();
    await click(".side .agent");
    await until(() => $("#agentView"), "the agent");
    const start = history.length;
    await click('#aLink a[href$="/diff"]');
    await until(() => line("\tthree()") && $("#agentView + .beside #diffView"), "the diff beside the agent");
    await click('#aLink a[href$="/pr"]');
    await until(() => $("#agentView + .beside #prView") && !$("#diffView"), "the PR in its place");
    await click('#prView a[href$="/diff"]');
    await until(() => line("\tthree()") && !$("#prView"), "the diff again");
    check(history.length === start + 1, "each page is in the history: " + (history.length - start));
    await click('#diffView [aria-label="Close"]');
    await until(() => !$("#diffView") && !$("#prView") && $("#agentView"), "one Close to leave them");
`+mobileEnd, "--window-size=1440,900", "--force-prefers-reduced-motion")
}

// Typing in a comment or receiving an unchanged state poll must not force
// CodeView to rebuild the visible diff shadow DOM, while tapping another line
// or opening a file must still work with fresh state.
func TestDiffPageCommentKeepsLines(t *testing.T) {
	t.Parallel()

	testMobilePage(t, diffStub+`<script>
let stateReads = 0;
const fetchDiff = window.fetch;
window.fetch = async (path, opts) => {
  if (path === "api/state") stateReads++;
  return fetchDiff(path, opts);
};
</script>`, diffHelpers+`
    location.hash = "#a/" + encodeURIComponent(agent.pane) + "/diff";
    await until(() => line("\tthree()"), "the lines");
    line("\tthree()").click();
    await until(() => document.activeElement?.ariaLabel === "Comment on line 12", "the box");

    // Type one character first so the bottom #sendNotes toolbar is already mounted
    // (its appearance resizes the scroll area once).
    await input("#diffView textarea", "C");
    await until(() => $("#sendNotes"), "send toolbar");

    const beforeLine = line("\tthree()");
    let shadowMutations = [];
    const obs = new MutationObserver(list => {
      for (const m of list) shadowMutations.push(m.target.nodeName + ":+" + m.addedNodes.length + ":-" + m.removedNodes.length);
    });
    for (const c of shown()) {
      obs.observe(c.shadowRoot, {childList: true, subtree: true});
    }

    const msg = "Check this line";
    for (let i = 2; i <= msg.length; i++) {
      await input("#diffView textarea", msg.slice(0, i));
    }
    check($("#sendNotes").textContent.includes("1 comment"), "comment count: " + $("#sendNotes")?.textContent);
    check(shadowMutations.length === 0, "typing rebuilt diff shadow DOM: " + shadowMutations.join(", "));
    check(line("\tthree()") === beforeLine, "typing replaced diff line element");

    const beforePolls = stateReads;
    await later(() => stateReads > beforePolls, "a state poll");
    await wait(50);
    check(shadowMutations.length === 0, "state poll rebuilt diff shadow DOM: " + shadowMutations.join(", "));
    check(line("\tthree()") === beforeLine, "state poll replaced diff line element");

    // Tapping another line still uses fresh state (keeps the first note, opens the second).
    line("\ttwo()").click();
    await until(() => document.activeElement?.ariaLabel === "Comment on line 11", "the second box");
    check(boxes().join("|") === "Check this line|", "boxes: " + boxes().join("|"));

    shadowMutations = [];
    await input("#diffView textarea", "Why gone?");
    check($("#sendNotes").textContent.includes("2 comments"), "two comments: " + $("#sendNotes")?.textContent);
    check(shadowMutations.length === 0, "typing second comment rebuilt diff shadow DOM: " + shadowMutations.join(", "));

    // Opening a collapsed file still updates the view.
    await click(".fileHead[aria-expanded=false]");
    await until(() => line("line 5"), "expanded file lines");
`+mobileEnd, "--window-size=390,844", "--force-prefers-reduced-motion")
}
