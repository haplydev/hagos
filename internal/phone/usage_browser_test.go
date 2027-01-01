package phone

import "testing"

// usageStub answers GET /api/usage with usageReply, or with usageStatus
// when that is set, and counts the reads.
const usageStub = mobileStub + `<script>
let usageReply = {plans:[]}, usageStatus = 0, usageReads = 0;
const fetchUsageOther = window.fetch;
window.fetch = async (path, opts) => {
  if (path !== "api/usage") return fetchUsageOther(path, opts);
  usageReads++;
  if (usageStatus) return new Response("404 page not found", {status: usageStatus});
  return new Response(JSON.stringify(usageReply));
};
</script>`

func TestUsageInThePage(t *testing.T) {
	t.Parallel()

	const stub = usageStub + `<script>
const usageNow = Date.now();
const at = ms => new Date(usageNow + ms).toISOString();
usageReply = {
  plans: [
    {tool:"claude-code", title:"Claude Code (max)", limited:false, seen:at(-60000), windows:[
      {name:"5h", title:"5 hours", used:42.4, resetsAt:at(2*3600e3)},
      {name:"7d", title:"week", used:75.6, resetsAt:at(3*86400e3)},
    ]},
    {tool:"codex", title:"Codex (plus)", status:"limit reached", limited:true, seen:at(-60000), windows:[
      {name:"5h", title:"5 hours", used:100},
      {name:"7d", title:"week", used:1250},
    ]},
    {tool:"x", title:"<img src=x onerror=window.pwned=1>" + " long".repeat(60), seen:"0001-01-01T00:00:00Z", windows:[
      {name:"5h", used:"lots"},
      {name:"7d", title:"week", used:80, resetsAt:at(-60000)},
      null,
    ]},
    "not a plan",
    {tool:"agy", windows:"none"},
    {tool:"antigravity", title:"Antigravity (gemini)", windows:[{name:"1d", title:"1d", used:10}]},
  ],
  hint: "Claude Code's limits are not seen yet: hagos usage --install",
};
</script>`
	const check = mobileHelpers + `
    await until(()=>$("#usage .plan"),"usage");
    const sections=[...document.querySelectorAll(".wrap section")];
    check(sections.indexOf($("#usage"))>sections.indexOf($("#agentCount").closest("section")),"usage is not below the agents");
    const plans=[...document.querySelectorAll("#usage .plan")];
    check(plans.length===5,"plans: "+plans.length);
    const cells=p=>[...p.querySelectorAll(".window")].map(w=>w.classList.contains("none")?w.textContent:({
      text:w.querySelector(".line").textContent, level:w.dataset.level,
      bar:w.querySelector("[role=progressbar]").getAttribute("aria-valuenow"), resets:w.querySelector("small").textContent}));
    const [claude,codex,odd,agy,gemini]=plans.map(cells);
    // All plans share the columns, shortest first, as in the Mac app.
    check(claude.length===3&&claude[1]==="–"&&claude[2].text.startsWith("week"),"columns: "+JSON.stringify(claude));
    check(gemini.length===3&&gemini[0]==="–"&&gemini[1].text==="1d10%"&&gemini[2]==="–","missing windows: "+JSON.stringify(gemini));
    check(plans[0].querySelector("strong").textContent==="Claude Code (max)","plan title");
    check(/^seen \d\d:\d\d$/.test(plans[0].querySelector(".line small").textContent),"seen: "+plans[0].querySelector(".line small").textContent);
    // Two hours from now is tomorrow late in the evening, with its day.
    check(claude[0].text==="5 hours42%"&&claude[0].level==="ok"&&claude[0].bar==="42"&&/^resets ([A-Z][a-z]{2} )?\d\d:\d\d$/.test(claude[0].resets),"5 hours: "+JSON.stringify(claude[0]));
    check(claude[2].text==="week76%"&&claude[2].level==="high"&&/^resets [A-Z][a-z]{2} \d\d:\d\d$/.test(claude[2].resets),"week: "+JSON.stringify(claude[2]));
    const status=plans[1].querySelector(".line small");
    check(status.textContent==="limit reached"&&status.classList.contains("bad"),"limit reached status");
    check(codex[0].text==="5 hours100%"&&codex[0].level==="full"&&codex[0].bar==="100","full window: "+JSON.stringify(codex[0]));
    check(codex[2].text==="week999%"&&codex[2].bar==="100","use over all reason: "+JSON.stringify(codex[2]));
    check(!window.pwned&&!$("#usage img"),"plan title was taken as HTML");
    check(!plans[2].querySelector(".line small"),"a zero seen time was shown");
    check(odd.length===3&&odd[0].text==="5h0%","window without title or number: "+JSON.stringify(odd));
    check(odd[2].text==="week0%"&&odd[2].resets==="reset since"&&odd[2].level==="ok","window that reset since: "+JSON.stringify(odd[2]));
    check(plans[3].querySelector("strong").textContent==="agy"&&!agy.length,"plan without windows");
    check($(".usageHint").textContent.includes("hagos usage --install"),"hint");
    check(document.documentElement.scrollWidth<=innerWidth&&plans.every(p=>p.scrollWidth<=p.clientWidth+1),"usage overflowed");
    check(usageReads===1,"usage read "+usageReads+" times");
` + mobileEnd
	testMobilePage(t, stub, check, "--window-size=320,640", "--force-prefers-reduced-motion")
}

// A hub from before GET /api/usage answers 404: no section, the rest of
// the dashboard works, and the page does not ask again.
func TestUsageOlderHub(t *testing.T) {
	t.Parallel()

	const stub = usageStub + `<script>usageStatus = 404;</script>`
	const check = mobileHelpers + `
    await until(()=>$(".agent"),"agents");
    await until(()=>usageReads>0,"usage read");
    await wait(500);
    check(!$("#usage"),"usage section without usage");
    check(!$(".failure"),"a missing /api/usage was shown as a failure");
    check(usageReads===1,"usage read "+usageReads+" times");
` + mobileEnd
	testMobilePage(t, stub, check, "--window-size=320,640", "--force-prefers-reduced-motion")
}
