package phone

import "testing"

func TestWorkstreamsInThePage(t *testing.T) {
	testMobilePage(t, mobileStub+`<script>
const ws="pay-with-vipps";
state.agents=[
  {name:ws, repo:"hagos/workstreams", pane:"w1:p1", status:"idle", kind:"claude", workstream:ws, lead:true},
  {name:"button", repo:"acme/shop", pane:"w2:p1", status:"working", kind:"claude", workstream:ws},
  {name:"left-over", repo:"acme/shop", pane:"w3:p1", status:"idle", kind:"claude", workstream:"ended-one"},
  {name:"fix-auth", repo:"acme/shop", pane:"w4:p1", status:"idle", kind:"claude"},
];
const stream={name:ws, goal:"Pay <img src=x onerror=window.pwned=1> "+"long-goal-".repeat(30), status:"planning", waits:"you: your go to the plan",
  go:true, done:0, repos:["shop","api"], pieces:[]};
const plan={status:"planning", at:"2026-12-23T10:00:00.123456789+01:00", plan:"1. **shop**: <b id=evil>the button</b>\nrepos: shop, api"};
let goRefuse="the lead changed the plan just now";
const looks=[], stubFetch=window.fetch;
window.fetch=async(path,opts)=>{
  if(!path.startsWith("api/workstreams/"))return stubFetch(path,opts);
  if(opts.method==="POST"){
    mobilePosts.push([path,JSON.parse(opts.body)]);
    if(goRefuse)return new Response(goRefuse,{status:409});
    plan.status=stream.status="active"; stream.go=false; stream.waits="the work in button (shop)"; stream.done=1;
    stream.pieces=[
      {name:"keys", repo:"api", status:"merged", pr:"https://github.com/acme/api/pull/12", prState:"merged"},
      {name:"button", repo:"shop", pane:"w2:p1", status:"idle", task:"Add the button"},
      {name:"icon", repo:"ui", status:"removed", pr:"javascript:alert(1)"},
      {repo:"reports", queue:7, status:"queued", waits:"room "+"x".repeat(200)},
    ];
    return new Response(JSON.stringify({message:ws+" may start work in: shop, api."}));
  }
  looks.push(path);
  return new Response(JSON.stringify(plan));
};
</script>`, mobileHelpers+`
    const again=async(what,fn)=>{ window.dispatchEvent(new Event("online")); await until(fn,what); };
    const names=()=>[...document.querySelectorAll("#agents .agent .agentName")].map(e=>e.textContent).join();
    const posts=()=>mobilePosts.filter(([p])=>p.startsWith("api/workstreams/"));

    // An older hub sends no workstreams: all agents are in the list.
    await until(()=>$(".agent"),"agents");
    check(!$(".stream")&&names().includes("button"),"an older hub: "+names());

    // Its agents are under it, closed at first, and not also in the list.
    state.workstreams=[stream];
    await again("the workstream",()=>$(".stream"));
    check(names()==="fix-auth,left-over","agents in the list: "+names());
    check($(".stream").textContent.includes("your go to the plan"),"what it waits for");
    check(!window.pwned&&!$(".stream img"),"the goal became HTML");
    check($(".filters .blockedFilter").closest("label,div").textContent.includes("1"),"your go does not count as Needs you");
    await click(".stream .toggle");
    check(names()===ws+",button,fix-auth,left-over","opened: "+names());
    check(localStorage.getItem("openStreams")===JSON.stringify([ws]),"does not remember it is open");
    await click(".stream .toggle");
    await click(".filters .blockedFilter");
    check($(".stream")&&!$("#agents .agent"),"Needs you: "+names());
    await click(".filters .workingFilter");
    check(names()==="button","Working: "+names());
    await click(".filters .loopsFilter");
    check(!$(".stream"),"a workstream under Loops");
    await click(".filters .allFilter");
    check(names()==="fix-auth,left-over","the filter opened it for good: "+names());

    // Its page: the plan, and your go to the plan you see.
    await click(".stream > a");
    await until(()=>$("#go"),"the Go button");
    check(!$("#evil")&&$(".planText strong").textContent==="shop","the plan's text");
    check($("#workstreamView .agent").getAttribute("href")==="#a/w1%3Ap1","the lead first");
    for(const sel of ["#workstreamView .scroll",".planText",".stream"]){
      check($(sel).scrollWidth<=$(sel).clientWidth+1,"horizontal overflow "+sel);
    }
    state.agents[0].status="working";
    await again("a lead that works",()=>$("#go").disabled);
    state.agents[0].status="idle";
    await again("a lead that waits",()=>!$("#go").disabled);
    await click("#go");
    await until(()=>$(".option"),"the question");
    check(!posts().length,"went without asking");
    await click(".option");
    await until(()=>document.body.textContent.includes(goRefuse),"why it was refused");
    check(posts()[0][0]==="api/workstreams/"+ws+"/go"&&posts()[0][1].plan===plan.at,"wrong request "+JSON.stringify(posts()));

    goRefuse="";
    await until(()=>!$(".option")&&!$("#go").disabled,"ready again");
    await click("#go");
    await until(()=>$(".option"),"the question again");
    await click(".option");
    await until(()=>!$("#go")&&$("#pieces"),"the pieces");
    const rows=[...document.querySelectorAll("#pieces .piece")];
    check(rows.length===4,"pieces: "+rows.length);
    check(rows[0].getAttribute("href")==="https://github.com/acme/api/pull/12"&&rows[0].textContent.includes("#12"),"a merged piece opens its PR");
    check(rows[1].getAttribute("href")==="#a/w2%3Ap1"&&rows[1].textContent.includes("Working"),"a piece shows its agent as it is now");
    check(!rows[2].getAttribute("href"),"a link that is not a web page");
    check(rows[3].textContent.includes("Queued #7")&&rows[3].textContent.includes("room x"),"a queued piece");
    check($("#workstreamView .scroll").scrollWidth<=$("#workstreamView .scroll").clientWidth+1,"the pieces overflow");
    check(!$(".planFold").open,"the plan stays open after go");

    // The lead stopped: say how to start it again.
    state.agents.shift();
    await again("how to start the lead",()=>$(".noLead")?.textContent.includes("hagos --repo workstreams -b "+ws));
    check(!$(".noLead").textContent.includes("Hagos starts it"),"an older hub starts no lead");
    stream.leadCommand="hagos --repo workstreams -b "+ws+" -H 'codex'"; stream.leadReturns=true;
    await again("that it comes back",()=>$(".noLead").textContent.includes("Hagos starts it again when"));
    stream.leadFull=true;
    await again("that it waits for room",()=>$(".noLead").textContent.includes("when there is room"));
    check(!$(".noLead").textContent.includes("something happens"),"two reasons: "+$(".noLead").textContent);
    check($(".noLead code").textContent===stream.leadCommand,"the command: "+$(".noLead code").textContent);
    check($("#workstreamView .scroll").scrollWidth<=$("#workstreamView .scroll").clientWidth+1,"the command overflows");

    await click("#workstreamBack");
    await until(()=>!$("#workstreamView"),"back");
    state.streamsError="Could not read the workstreams: locked"; state.workstreams=[];
    await again("the error",()=>$("#agents .failure"));
    check(names().includes("button"),"agents lost with the error: "+names());
`+mobileEnd, "--window-size=320,640", "--force-prefers-reduced-motion")
}
