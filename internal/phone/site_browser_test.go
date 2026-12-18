package phone

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/haplydev/hagos/internal/harness"
)

// Check both copies of the dashboard and compare the expanded keyboard
// with the keys the real phone app shows.
func TestSitePhoneDemo(t *testing.T) {
	data, err := os.ReadFile("../../phone/src/keys.json")
	if err != nil {
		t.Fatal(err)
	}
	var keys [][2]string
	if err := json.Unmarshal(data, &keys); err != nil {
		t.Fatal(err)
	}
	var labels []string
	for _, k := range keys {
		labels = append(labels, k[0])
	}
	want, err := json.Marshal(labels)
	if err != nil {
		t.Fatal(err)
	}

	var kindList []string
	for _, h := range harness.All() {
		kindList = append(kindList, h.Kind)
	}
	kinds, err := json.Marshal(kindList)
	if err != nil {
		t.Fatal(err)
	}

	testBrowserPage(t, "../../site/index.html", "", mobileHelpers+`
    const keys = Array.from(document.querySelectorAll("#phone .keys span"), el => el.textContent);
    check(JSON.stringify(keys) === JSON.stringify(`+string(want)+`), "wrong phone keyboard: " + keys);
    for (const demo of ["#heroPhone", "#phone"]) {
      const dashboard = $(demo + " .dashboard");
      check(dashboard && $(demo + " .fab"), "missing New work button in " + demo);
      check(dashboard.querySelector(".filters .blocked")?.textContent === "1", "missing Needs you count in " + demo);
      check($(demo + " .section .n").textContent === "1", "agent count leaked into drafts count in " + demo);
    }
    const kinds = `+string(kinds)+`;
    const textKinds = Array.from(document.querySelectorAll("#heroPhone .tag, #phone .tag"), el => el.textContent).filter(k => kinds.includes(k));
    check(!textKinds.length, "harness shown as a text tag, not its logo: " + textKinds);
    const sheet = $("#phone .sheet");
    check(sheet?.classList.contains("open") && sheet.textContent.includes("Save draft") && sheet.textContent.includes("Build"), "missing open New work sheet");
    check(!$("#heroPhone .sheet"), "hero phone kept the New work sheet");
    const shown = s => $("#phone " + s).getBoundingClientRect().width > 0;
    const background = s => getComputedStyle($(s)).backgroundColor;
    const light = background("#phone .pa");
    check(shown(".light-only") && !shown(".dark-only") && !shown(".ink-only"), "wrong light controls");
    await click("#dark");
    check(background("#phone .pa") !== light && background("#heroPhone .pa") === light, "dark theme leaked or did not apply");
    check(shown(".dark-only") && !shown(".light-only") && !shown(".ink-only"), "wrong dark controls");
    await click("#eink");
    check(shown(".counts .ink-only") && !shown(".spin"), "E Ink counts still rely on color");
    check(background("#phone .screen") === "rgb(255, 255, 255)", "dark E Ink terminal");
    await click("#light");
    check(background("#phone .pa") === light && !shown(".ink-only"), "theme did not reset");
  `+mobileEnd, "--window-size=1200,900", "--force-prefers-reduced-motion")
}
