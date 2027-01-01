package phone

import "testing"

// Run without Chrome's reduced motion flag. The theme has to stop both
// CSS spinners and the page transitions started by JavaScript.
const einkStub = mobileStub + `<script>
let states=0, screens=0, failScreen=false;
agent.url="https://example.com";
state.agents.push({...agent, name:"another", status:"working", pane:"w3:p1"});
const fetchOther=window.fetch;
window.fetch=async (path,opts)=>{
  if(path==="api/state")states++;
  if(!path.endsWith("/screen"))return fetchOther(path,opts);
  screens++;
  if(failScreen)return new Response("Try later",{status:503});
  return new Response(JSON.stringify({lines:[{bar:"#111111",runs:[
    {t:"output "+screens,fg:"#ffffff",bg:"#eeeeee",dim:true},
    {t:"inverse",fg:"screen",bg:"screen-text",b:true},
    {t:"https://example.com",link:true,fg:"#ffff00"}
  ]}]}));
};
</script>`

func TestEInkTheme(t *testing.T) {
	t.Parallel()

	testMobilePage(t, einkStub, mobileHelpers+`
    await until(()=>$(".agent"),"agents");
    check(!$(".refresh"),"extra controls on ordinary screens");
    await click('#home header [aria-label="More"]');
    await click(choice+" section button:last-child");
    check($(choice+" > header h1")?.textContent==="Theme","no theme picker");
    await click(choice+" section button:last-child");
    check(localStorage.getItem("theme")==="eink" && $("#theme").ariaLabel==="Theme: E Ink","theme not saved");
    const style=s=>getComputedStyle($(s));
    check(style("#home").backgroundColor==="rgb(255, 255, 255)" && style("#home").colorScheme==="light","dark OS overrode paper");
    check(style(".status.working svg").animationName==="none","working icon still spins");
    check($(".counts .working svg") && $(".counts .blocked svg"),"counts depend on color");
    await click(".composeShortcut");
    await input("#task","New task");
    check(style("#start").color==="rgb(255, 255, 255)" && style("#start").backgroundColor==="rgb(0, 0, 0)","unreadable Build button");
    await click("#composeSheet > header > button:first-of-type");
    const before=states;
    agent.name="refreshed";
    await click('[aria-label="Refresh dashboard"]');
    check(states===before+1 && $(".agent:has(.status.blocked)").textContent.includes("refreshed"),"manual dashboard refresh");
    await click(".agent:has(.status.blocked)");
    await until(()=>$("#screen a"),"terminal");
    check(!$("#agentView").getAnimations().length,"terminal slid in");
    check(parseFloat(style("#screen").fontSize)>=18 && style(".terminal").backgroundColor==="rgb(255, 255, 255)","small or dark terminal");
    for(const el of document.querySelectorAll("#screen span, #screen a")){
      const s=getComputedStyle(el);
      check(s.color==="rgb(0, 0, 0)" && s.opacity==="1" && s.backgroundColor!==s.color,"unreadable "+el.textContent);
    }
    const after=states;
    await wait(5500);
    check(states===after && screens===1,"still polling at normal speed");
    await wait(5000);
    check(states===after+1 && screens===2,"automatic refresh stopped or doubled");
    await input("#msg","draft");
    failScreen=true;
    await click('[aria-label="Refresh terminal"]');
    check($("#note")?.textContent.includes("Try later") && $("#screen").textContent.includes("output 2"),"failed read lost the screen");
    failScreen=false;
    await click('[aria-label="Refresh terminal"]');
    check(!$("#note") && $("#screen").textContent.includes("output 4") && $("#msg").value==="draft","terminal retry lost the draft or missed the update");
    await click('[data-key="1"]');
    await until(()=>screens===5,"quick update after a key");
    await click('#agentView [aria-label="Back"]');
    await until(()=>!$("#agentView"),"back");
    await click("#theme");
    await click(choice+" section button:first-child");
    check(!localStorage.getItem("theme") && !$(".refresh") && !$(".counts svg"),"system theme did not restore the dashboard");
    const normal=states;
    await wait(4500);
    check(states===normal+1,"normal polling did not resume");
  `+mobileEnd, "--window-size=700,1120", "--force-dark-mode")
}

func TestEInkSavedTheme(t *testing.T) {
	t.Parallel()

	testMobilePage(t, einkStub+`<script>localStorage.setItem("theme","eink")</script>`, mobileHelpers+`
    await until(()=>$(".agent"),"agents");
    check($("#home .refresh")?.offsetWidth,"saved theme ignored");
    await click(".agent:has(.status.blocked)");
    for(const sel of ["#home","header","#agentView > header",".controls","#screen"]){
      const el=$(sel);
      check(el.scrollWidth<=el.clientWidth+1,"horizontal overflow "+sel);
    }
    check(parseFloat(getComputedStyle($("#screen")).fontSize)>=16,"small terminal");
  `+mobileEnd, "--window-size=320,640")
}
