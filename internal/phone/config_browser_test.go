package phone

import "testing"

func TestWebConfig(t *testing.T) {
	const stub = mobileStub + `<script>
state.editConfig = true;
const reads = [], saves = [];
let version = "repo";
const fetchOther = window.fetch;
window.fetch = async (path, opts) => {
  if (!path.startsWith("api/config")) return fetchOther(path, opts);
  if (opts.method === "POST") {
    saves.push([path, JSON.parse(opts.body)]);
    if (saves.at(-1)[1].version === "repo") {
      version = "new";
      return new Response("Settings changed. Reload.", {status:409});
    }
    return new Response(JSON.stringify({message:"Saved config.toml"}));
  }
  reads.push(path);
  const scoped = path !== "api/config";
  return new Response(JSON.stringify({
    file:"config.toml", version:scoped ? version : "hub", table:scoped ? "repos.other" : "",
    mine:scoped ? {auto_ship:"draft", max_children:"0"} : {auto_review:"false"},
    inherited:{harness:"codex", auto_review:"true", auto_ship:"false", max_children:"5"},
    localFile:"hagos.toml", local:scoped ? {self_review:"false"} : {}
  }));
};
</script>`
	const check = mobileHelpers + sheetDrag + `
    await until(() => $(".agent"), "agents");
    check(!reads.length, "read config for the dashboard");
    await click('#home header [aria-label="More"]');
    const item = [...document.querySelectorAll(choice+" section button")].find((b) => b.textContent.startsWith("Config"));
    check(item, "no Config in More");
    item.click();
    await until(() => $("#configSave") && !$(choice), "config editor");
    check($("#configSave").disabled && $("#config-auto_review").value === "false", "explicit off not selected");
    check($("#config-default_repo") && $("#config-harness").options[0].text.includes("codex"), "hub defaults");
    await input("#configRepo", "other");
    await until(() => $("#configSheet").textContent.includes("repos.other"), "repo settings");
    check(!$("#config-default_repo") && $("#config-max_children").value === "0", "repo shows hub-only field or lost zero");
    check($("#configSheet").textContent.includes("hagos.toml sets Off"), "missing checkout override");
    check($("#config-auto_ship").value === "draft" && $("#config-auto_review").options[0].text.includes("On"), "missing default");
    check($("#configSheet > section").scrollWidth <= $("#configSheet > section").clientWidth + 1, "overflow");

    await input("#config-auto_review", "false");
    await input("#config-auto_ship", "/default");
    await input("#config-max_children", "12");

    if (!document.documentElement.classList.contains("wide")) {
      const sheet = $("#configSheet");

      // Chrome's virtual clock runs timers but can leave a slide on its first frame.
      const settledTop = () => {
        for (const slide of sheet.getAnimations()) slide.finish();
        return sheet.getBoundingClientRect().top;
      };
      const top = settledTop();

      dragSheet($("#configSheet > header"));
      if (!matchMedia("(prefers-reduced-motion: reduce)").matches) {
        check(top < innerHeight && settledTop() >= innerHeight - 1, "Config did not slide away");
      }
      await until(() => $(choice)?.textContent.includes("Discard changes?"), "discard after swipe");
      await click(choice+" > header button");

      await until(() => !$(choice) && sheet.matches("[data-open]:not([inert])") &&
        Math.abs(settledTop() - top) < 1, "Config to return after cancel");
      check($("#config-max_children").value === "12" && !$("#configSave").disabled, "lost edits after swipe");
    }

    await input("#configRepo", "");
    await until(() => $(choice), "discard question");
    await click(choice+" > header button");
    check($("#configRepo").value === "other" && reads.length === 2, "lost changes on cancel");
    window.dispatchEvent(new Event("online"));
    $("#configForm").requestSubmit();
    $("#configForm").requestSubmit();
    await until(() => $("#configForm .failure"), "conflict");
    check(saves.length === 1 && reads.length === 2, "duplicate save or load");
    const [path, body] = saves[0];
    check(path === "api/config?repo=other" && body.version === "repo", "wrong target");
    const c = body.changes;
    check(Object.keys(c).length === 3 && c.auto_review === "false" && c.auto_ship === null && c.max_children === "12", JSON.stringify(c));
    check($("#config-max_children").value === "12" && $("#configForm").textContent.includes("Settings changed"), "lost edit after error");

    await click("#configForm .configActions .link");
    await click(choice+" section button");
    await until(() => reads.length === 3 && $("#configSave")?.disabled, "reload after conflict");
    check($("#config-max_children").value === "0" && !$("#configForm .failure"), "stale edits after reload");
    await input("#config-review_harness", "");
    await click("#configSave");
    await until(() => !$("#configSheet"), "saved settings");
    check(saves[1][1].version === "new" && saves[1][1].changes.review_harness === "", "new version or explicit automatic reviewer lost");
    check(saves.length === 2 && document.body.innerText.includes("Saved config.toml"), "no save confirmation");
` + mobileEnd
	t.Run("390,844 with motion", func(t *testing.T) {
		testMobilePage(t, stub, check, "--window-size=390,844", "--force-prefers-no-reduced-motion")
	})
	for _, size := range []string{"390,844", "1440,900"} {
		t.Run(size, func(t *testing.T) {
			testMobilePage(t, stub, check, "--window-size="+size, "--force-prefers-reduced-motion")
		})
	}
}
