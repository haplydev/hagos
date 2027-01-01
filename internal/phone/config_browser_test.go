package phone

import "testing"

func TestWebConfig(t *testing.T) {
	t.Parallel()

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
		t.Parallel()
		testMobilePage(t, stub, check, "--window-size=390,844", "--force-prefers-no-reduced-motion")
	})
	for _, size := range []string{"390,844", "1440,900"} {
		t.Run(size, func(t *testing.T) {
			t.Parallel()
			testMobilePage(t, stub, check, "--window-size="+size, "--force-prefers-reduced-motion")
		})
	}
}

func TestWebPluginConfig(t *testing.T) {
	t.Parallel()

	const stub = mobileStub + `<script>
state.editConfig = state.editPlugins = true;
const saves = [];
let budget = {state:"installed"};
let reads = 0;
const otherFetch = window.fetch;
window.fetch = async (path, opts) => {
  const ok = (value) => new Response(JSON.stringify(value));
  if (path === "api/config") return ok({file:"config.toml",version:"hub",mine:{},inherited:{}});
  if (!path.startsWith("api/config/plugins")) return otherFetch(path, opts);
  if (opts.method === "POST") {
    saves.push([path, JSON.parse(opts.body)]);
    if (saves.length === 1) return new Response("Reload the settings.", {status:409});
    return ok({message:"Saved plugin settings"});
  }
  reads++;
  return ok([
    {name:"digest",about:"morning summary",on:true,version:"digest"+reads,state:"on",installed:true,
     fields:[{key:"at",label:"Times of day",kind:"times",value:"07:00",default:"07:00"},
             {key:"days",label:"Days",kind:"days",value:"mon, fri",default:"Every day"}]},
    {name:"budget",...budget,installed:true,version:"budget",
     fields:[{key:"pause_at",kind:"percent",label:"Pause loops at (%)",default:"80"},
             {key:"max_worktree_usd",kind:"cost",label:"Cost alert per worktree (USD)",value:budget.on === undefined ? undefined : "0",default:"0 (off)"}]},
    {name:"custom",state:"broken",installed:true,on:true,version:"custom"},
    {name:"ask",state:"installed",installed:true,version:"setup"},
    {name:"sentry",state:"installed",installed:true},
    {name:"renovate",state:"installed",installed:true,version:"first",
     fields:[{key:"repos",kind:"repos",label:"Repositories",choices:{api:"me/api",app:"me/app"}},
             {key:"approve",kind:"toggle",label:"Approve eligible Renovate PRs",default:"false"},
             {key:"release_notes",kind:"toggle",label:"Comment on release notes",default:"false"},
             {key:"review_requests",kind:"toggle",label:"Start agents for review requests",default:"false"}]},
    {name:"missing",state:"off",installed:false,on:false,version:"missing"}
  ]);
};
</script>`
	const check = mobileHelpers + `
    await until(() => $(".agent"), "agents");
    await click('#home header [aria-label="More"]');
    [...document.querySelectorAll(choice+" section button")].find((b) => b.textContent.startsWith("Config")).click();
    await until(() => $("#configPlugins") && !$(choice), "config editor");
    check(!reads, "read plugins before opening list");
    await click("#configPlugins");
    await until(() => $("#pluginList"), "plugin list");
    check($("#pluginList").textContent.includes("morning summary") && !$("#configSave"), "list missing description or editable");
    check($("#pluginList").textContent.includes("Ready to set up"), "new plugins hard to find");

    await click("[data-plugin=budget]");
    check($("#plugin-pause_at") && !$("#plugin-on").checked &&
      !$("#pluginForm").textContent.includes("budget resume"), "resume hint on first Budget setup");
    budget = {state:"off",on:false};
    await click("#pluginForm > button");

    await click("[data-plugin=sentry]");
    check(!$("#plugin-on") && $("#pluginForm").textContent.includes("hagos config edit"), "missing setup instructions");
    await click("#pluginForm > button");
    await click("[data-plugin=missing]");
    check($("#plugin-on").disabled && $("#pluginForm").textContent.includes("Install"), "off and missing plugin");
    await click("#pluginForm > button");
    await click("[data-plugin=custom]");
    check($("#pluginForm").textContent.includes("hagos doctor") && $("#plugin-on").checked, "broken plugin not diagnosable");
    await click("#pluginForm > button");
    await click("[data-plugin=digest]");
    check($("#plugin-at").value === "07:00" && $('[data-day=mon]').ariaPressed === "true", "digest fields");
    const first = reads;
    await input("#plugin-at", "09:30, 17:15");
    await click("[data-day=fri]");
    await click("#plugin-on");
    await click("#pluginForm > button");
    await click(choice+" > header button");
    await click("#configSave");
    await until(() => $("#configForm .failure"), "stale edit");
    check(reads === first && $("#plugin-at").value === "09:30, 17:15" && !$("#plugin-on").checked, "draft lost");
    const [path, body] = saves[0];
    check(path === "api/config/plugins/digest" && body.version === "digest"+first &&
      body.changes.days === "mon" && body.changes.on === "false" && body.changes.at === "09:30, 17:15", JSON.stringify(body));
    await click(".configActions .link");
    await click(choice+" section button");
    await click("[data-plugin=digest]");
    check($("#configSave").disabled && $("#plugin-on").checked, "reload kept draft");
    await input("#plugin-at", "");
    await click("#configSave");
    await click("[data-plugin=budget]");
    check(saves[1][1].changes.at === null && Object.keys(saves[1][1].changes).length === 1, "default did not clear");
    check($("#plugin-max_worktree_usd").value === "0" && !$("#plugin-on").checked &&
      $("#pluginForm").textContent.includes("budget resume"), "budget zero, off or resume hint lost");
    await click("#plugin-on");
    await input("#plugin-pause_at", "88.5");
    await click("#configSave");
    await until(() => $("#pluginList"), "saved budget");
    check(saves[2][0] === "api/config/plugins/budget" && saves[2][1].changes.on === "true" &&
      saves[2][1].changes.pause_at === "88.5", JSON.stringify(saves[2]));

    await click("[data-plugin=renovate]");
    check($("#plugin-on") && !$("#plugin-on").checked && !$("#plugin-approve").checked &&
      !$("#plugin-review_requests").checked && !$("#plugin-release_notes").checked, "missing or enabled Renovate controls");
    await click("#plugin-on");
    check($("#configSave").disabled && $("#pluginForm").textContent.includes("at least one repo"), "enabled without repos");
    await input("#plugin-repos", "api");
    await input("#plugin-repos", "app");
    check(!$("#configSave").disabled && !$("#plugin-repos option[value=api]"), "missing selection or duplicate repo");
    await click('#pluginForm [aria-label="Remove me/api"]');
    await click("#plugin-approve");
    await click("#plugin-release_notes");
    await click("#plugin-release_notes");
    check($("#configSheet > section").scrollWidth <= $("#configSheet > section").clientWidth + 1, "plugin form overflow");
    await click("#configSave");
    await until(() => $("#pluginList"), "saved Renovate");
    const [url, setup] = saves[3];
    check(url === "api/config/plugins/renovate" && setup.version === "first" && setup.changes.on === "true" &&
      setup.changes.repos === "app" && setup.changes.approve === "true" &&
      Object.keys(setup.changes).length === 3, JSON.stringify(setup));

    await click("[data-plugin=ask]");
    await click("#plugin-on");
    await click("#plugin-on");
    check($("#configSave").disabled, "initial off did not clear draft");
    await click("#plugin-on");
    await click("#configSave");
    await until(() => $("#pluginList"), "saved Ask");
    check(saves[4][0] === "api/config/plugins/ask" && saves[4][1].changes.on === "true", JSON.stringify(saves[4]));
` + mobileEnd
	for _, size := range []string{"390,844", "820,1180", "1440,900"} {
		t.Run(size, func(t *testing.T) {
			t.Parallel()
			testMobilePage(t, stub, check, "--window-size="+size, "--force-prefers-reduced-motion")
		})
	}
}
