package phone

import (
	"strings"
	"testing"
)

// lastStateStub is a hub that is too busy to answer, and a phone that has the
// answer from LAST in its storage.
const lastStateStub = `<script>
const build = /Sources (\w+)/.exec([...document.childNodes].find(n => n.nodeType === 8).data)[1];
const agentNamed = name => ({name, repo:"owner/app", pane:"w1:p1", status:"idle", kind:"codex"});
const minutesAgo = n => Date.now() - n*60000;
const lastState = LAST;
if (lastState) localStorage.setItem("lastState", typeof lastState === "string" ? lastState : JSON.stringify(lastState));
let states = 0, release;
let answerState = () => new Promise((resolve, reject) => { release = {resolve, reject}; });
const answer = body => new Response(JSON.stringify(body));
// polls waits until n more reads of the state are done and shown.
const polls = async n => {
  for (const until = states + n + 1; states < until; ) await new Promise(r => setTimeout(r, 100));
  await new Promise(r => setTimeout(r, 100));
};
const hubState = (name, more) => answer({agents:[agentNamed(name)], repos:["owner/app"], kinds:["codex"], harness:"codex", ...more});
window.fetch = async path => {
  if (path === "api/state") { states++; return answerState(); }
  if (path.endsWith("/screen")) return answer({lines:[{runs:[{t:"ready"}]}]});
  return answer({prs:[], plans:[]});
};
</script>`

func testLastState(t *testing.T, last, check string) {
	t.Helper()
	testMobilePage(t, strings.Replace(lastStateStub, "LAST", last, 1), mobileHelpers+check+mobileEnd, "--window-size=390,844")
}

func TestLastStateShowsAtOnce(t *testing.T) {
	t.Parallel()

	testLastState(t, `{build, at: minutesAgo(5), state: {agents:[agentNamed("before")]}}`, `
    const text=()=>$("#home").textContent;
    await until(()=>release,"the first read");
    check($(".agent")&&text().includes("before"),"the list from last time is not there while the hub works");
    check(!$(".loading"),"still a loading page");
    check($("#conn").textContent==="Updating…","does not say that it is updating: "+$("#conn").textContent);

    // An alert for an agent the old list does not know: it is not gone.
    location.hash="#a/"+encodeURIComponent("w9:p9");
    await until(()=>$("#agentView"),"the agent's page");
    await wait(100);
    check(!$("#agentView").textContent.includes("has stopped"),"an agent that is not in the old list counts as stopped");
    await click('#agentView [aria-label="Back"]');
    await until(()=>!$("#agentView"),"the list again");

    // The hub cannot be reached: the list stays, and says how old it is.
    release.reject(new TypeError("offline"));
    await until(()=>$(".failure"),"the error");
    check($(".failure").textContent.includes("Can’t reach your Mac. This is from 5m ago."),"error: "+$(".failure").textContent);
    check(text().includes("before"),"the error took the list away");

    answerState=async()=>hubState("now");
    await click(".failure button");
    await until(()=>text().includes("now"),"the new list");
    check(!text().includes("before")&&!$(".failure")&&!$("#conn").textContent,"the old list or its marks stayed");
    const kept=()=>JSON.parse(localStorage.getItem("lastState"));
    await until(()=>kept().state.agents[0].name==="now","the new list to be kept");
    check(kept().build===build&&Date.now()-kept().at<60000,"kept with the wrong build or time");

    // Not on each poll, but when the phone hides the page.
    answerState=async()=>hubState("later");
    const before=states;
    for(let i=0;i<20&&!text().includes("later");i++)await wait(500);
    check(states>before&&text().includes("later"),"no new poll");
    check(kept().state.agents[0].name==="now","kept on every poll");
    Object.defineProperty(document,"visibilityState",{configurable:true,get:()=>"hidden"});
    document.dispatchEvent(new Event("visibilitychange"));
    await until(()=>kept().state.agents[0].name==="later","the newest list to be kept when hidden");
`)
}

// What another build kept can have another shape, and what is too old or
// broken helps nobody.
func TestLastStateNotUsed(t *testing.T) {
	t.Parallel()

	for name, last := range map[string]string{
		"nothing":          `null`,
		"another build":    `{build: "0000", at: minutesAgo(5), state: {agents:[agentNamed("before")]}}`,
		"from 2 days ago":  `{build, at: minutesAgo(2*24*60), state: {agents:[agentNamed("before")]}}`,
		"from the future":  `{build, at: minutesAgo(-60), state: {agents:[agentNamed("before")]}}`,
		"no state":         `{build, at: minutesAgo(5)}`,
		"broken":           `"{"`,
		"not even a state": `{build, at: minutesAgo(5), state: "before"}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			testLastState(t, last, `
    await until(()=>release,"the first read");
    check($(".loading")&&!$(".agent"),"shows a list");
    release.resolve(hubState("now"));
    await until(()=>$(".agent"),"the list");
`)
		})
	}
}

// A busy hub marks what it could not look at in time. Then the page asks again
// soon, and does not call an agent gone.
func TestStateFromABusyHub(t *testing.T) {
	t.Parallel()

	testLastState(t, `null`, `
    await until(()=>release,"the first read");
    answerState=async()=>hubState("now");
    release.resolve(hubState("before",{old:true}));
    await until(()=>$(".agent"),"the list");
    const began=Date.now();
    await until(()=>$("#home").textContent.includes("now"),"the next poll");
    check(Date.now()-began<2500,"waited as long as for a hub that is not busy");
`)
}

// The workstreams and the agents are looked at apart, so a new workstream can
// come before its lead. The page must not tell you to start a second one.
func TestWorkstreamFromABusyHub(t *testing.T) {
	t.Parallel()

	testLastState(t, `null`, `
    const workstreams=[{name:"pay", goal:"Pay", status:"planning", repos:[], pieces:[], leadCommand:"hagos -b pay"}];
    const lead={...agentNamed("pay"), workstream:"pay", lead:true};
    const text=()=>$("#workstreamView").textContent;
    location.hash="#w/pay";
    await until(()=>release,"the first read");
    let agents=[], old=true;
    answerState=async()=>answer({agents, old, workstreams, repos:["owner/app"], kinds:["codex"], harness:"codex"});
    release.resolve(await answerState());
    await until(()=>$("#workstreamView .goal"),"the workstream");
    check(!$(".noLead")&&text().includes("Loading…"),"says that the lead has stopped: "+text());

    agents=[lead];
    await until(()=>$("#leadMsg"),"the lead");
    check($("#workstreamView .chatMode input").checked,"the chat with the lead is not first");

    // A list that is complete tells the truth.
    agents=[]; old=false;
    await until(()=>$(".noLead"),"that the lead has stopped");
    check($(".noLead").textContent.includes("hagos -b pay"),"how to start it: "+text());

    // An old one after it says nothing new: the text stays while you read it.
    old=true;
    await polls(2);
    check($(".noLead")&&!text().includes("Loading…"),"the text went away: "+text());

    agents=[{...lead, pane:"w5:p1"}];
    await until(()=>$("#leadMsg"),"the new lead");
    check(!$(".noLead"),"still says that the lead has stopped");
`)
}

func TestStoppedAgentOnABusyHub(t *testing.T) {
	t.Parallel()

	testLastState(t, `null`, `
    const sub=()=>$("#agentView .sub").textContent;
    location.hash="#a/"+encodeURIComponent("w1:p1");
    await until(()=>release,"the first read");
    let agents=[], old=true;
    answerState=async()=>answer({agents, old, repos:["owner/app"], kinds:["codex"], harness:"codex"});
    release.resolve(await answerState());
    await polls(1);
    check(sub()==="Loading…","an old list says that the agent has stopped: "+sub());

    old=false;
    await until(()=>sub()==="This agent has stopped.","that it has stopped");
    old=true;
    await polls(2);
    check(sub()==="This agent has stopped.","the text went away: "+sub());

    agents=[agentNamed("back")];
    await until(()=>!sub().includes("stopped"),"the agent again");
`)
}
