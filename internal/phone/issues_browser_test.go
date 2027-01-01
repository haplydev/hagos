package phone

import "testing"

// TestIssuesSearchAndEmpty checks that the Issues page always says why its
// list is empty.
func TestIssuesSearchAndEmpty(t *testing.T) {
	t.Parallel()

	const stub = mobileStub + `<script>
let counts = {repos:[], loading:true};
const fetchMobile = window.fetch;
window.fetch = async (path, opts) => {
  if (path !== "api/issues/counts") return fetchMobile(path, opts);
  return new Response(JSON.stringify(counts));
};
</script>`
	const check = mobileHelpers + `
    const empty = () => $("#issuesBody .empty")?.textContent;
    const poll = async (fn, what) => { for (let i = 0; i < 100 && !fn(); i++) await wait(100); check(fn(), "no " + what + " after the next poll"); };

    await click(".composeShortcut");
    await click("#issues");
    await until(() => empty() === "Counting…", "loading text");

    const repos = Array.from({length: 6}, (_, i) => ({repo: "owner/project-" + i, open: i % 2}));
    counts = {repos, loading: true};
    await poll(() => $("#issuesRepos"), "repos");
    check(!empty(), "empty text beside a list: " + empty());

    // The repo can be one the hub has not counted yet.
    await input("#issuesBody input", "zzz");
    check(!$("#issuesRepos") && !$("#issuesNone") && empty() === "Counting…", "a search before all are counted says: " + empty());

    counts = {repos};
    await poll(() => empty() === "No matches", "text for a search with no match");

    await input("#issuesBody input", "project-2");
    check($("#issuesNone") && !empty(), "a match without open issues: " + empty());
` + mobileEnd
	testMobilePage(t, stub, check, "--window-size=390,844", "--force-prefers-reduced-motion")
}
