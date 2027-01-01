package phone

import "testing"

func TestWorkstreamsInThePage(t *testing.T) {
	t.Parallel()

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
    await click(".streamAgents");
    check(names()===ws+",button,fix-auth,left-over","opened: "+names());
    check(localStorage.getItem("openStreams")===JSON.stringify([ws]),"does not remember it is open");
    await click(".streamAgents");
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
    await until(()=>$(choice+" section button"),"the question");
    check(!posts().length,"went without asking");
    await click(choice+" section button");
    await until(()=>document.body.innerText.includes(goRefuse),"why it was refused");
    check(posts()[0][0]==="api/workstreams/"+ws+"/go"&&posts()[0][1].plan===plan.at,"wrong request "+JSON.stringify(posts()));

    goRefuse="";
    await until(()=>!$(choice+" section button")&&!$("#go").disabled,"ready again");
    await click("#go");
    await until(()=>$(choice+" section button"),"the question again");
    await click(choice+" section button");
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

    await click('#workstreamView [aria-label="Back"]');
    await until(()=>!$("#workstreamView"),"back");
    state.streamsError="Could not read the workstreams: locked"; state.workstreams=[];
    await again("the error",()=>$("#agents .failure"));
    check(names().includes("button"),"agents lost with the error: "+names());
`+mobileEnd, "--window-size=320,640", "--force-prefers-reduced-motion")
}

func TestNewWorkstreamInThePage(t *testing.T) {
	t.Parallel()

	testMobilePage(t, mobileStub+`<script>
const goal="Share the login of shop and deploy";
const repos=[
  {path:"~/dev/shop", name:"shop", ticked:true, why:"named in the goal"},
  {path:"~/dev/deploy", name:"deploy", ticked:true, why:"with shop in \"<img src=x onerror=window.pwned=1>\" (Dec 3)"},
  {path:"~/dev/auth", name:"auth", why:"shop uses it"},
  {path:"~/dev/"+"long-name-".repeat(12), name:"long-name-".repeat(12)},
  ...Array.from({length:14},(_,i)=>({path:"~/dev/tool-"+i, name:"tool-"+i})),
];
const asked=[], starts=[], stubFetch=window.fetch;
let failLook=true, refuse="this machine is full. Try again when there is room";
window.fetch=async(path,opts)=>{
  if(!path.startsWith("api/workstreams"))return stubFetch(path,opts);
  const body=JSON.parse(opts.body);
  if(path==="api/workstreams/repos"){
    asked.push(body.goal);
    if(failLook){failLook=false;return new Response("could not look for the repos: locked",{status:500});}
    return new Response(JSON.stringify({repos:body.goal===goal?repos:repos.map(r=>({...r,ticked:r.name==="auth"}))}));
  }
  starts.push(body);
  if(refuse){const why=refuse;refuse="";return new Response(why,{status:409});}
  state.jobs=[{id:"j1", text:body.goal, repo:"", harness:"codex", status:"done", log:"", name:"share-login", started:new Date().toISOString()}];
  state.agents.push({name:"share-login", repo:"hagos/workstreams", pane:"w9:p1", status:"working", kind:"codex", workstream:"share-login", lead:true});
  return new Response(JSON.stringify({id:"j1", message:"Starting the lead."}));
};
</script>`, mobileHelpers+`
    const chip=(path)=>$('[data-repo="~/dev/'+path+'"]');
    const on=()=>[...document.querySelectorAll('.repoChip[aria-pressed="true"]')].map(e=>e.dataset.repo.slice(6)).join();
    const tap=async(path)=>{ await until(()=>chip(path),"chip "+path); chip(path).click(); await wait(30); };

    // An older hub cannot start one.
    localStorage.setItem("history",JSON.stringify([{text:"Fix it",repo:"",agent:"codex",at:new Date().toISOString()}]));
    await click(".composeShortcut");
    check($("#newRepo")===null&&$("#issues")&&!$("#newStream"),"the button with an older hub");
    state.newWorkstream=true; state.repoDirs=["~/dev"];
    window.dispatchEvent(new Event("online"));
    await until(()=>$("#newStream"),"the button");
    const quick=$(".sheet .quick"), edge=quick.getBoundingClientRect().right;
    check(quick.children.length===4&&[...quick.children].every(e=>e.getBoundingClientRect().right<=edge+1&&e.scrollWidth<=e.clientWidth+1),"the buttons overflow");
    await click("#newStream");
    await until(()=>$("#streamGoal"),"the sheet");
    check(!$("#composeSheet"),"two sheets");
    check($("#streamStart").disabled&&!$(".streamRepos"),"starts without a goal");

    // The hub is asked once you stop typing.
    await input("#streamGoal","Share");
    await input("#streamGoal",goal);
    check($("#streamStart").disabled,"starts before the repos are known");
    await until(()=>$(".streamRepos .failure"),"why the look failed");
    check(asked.join()===goal,"asked for each letter: "+asked.join());
    await click(".streamRepos .failure .link");
    await until(()=>on()==="shop,deploy","the ticked repos, not "+on());
    check(chip("auth")&&!chip("tool-1"),"the likely ones only");
    check(!starts.length,"Retry started it");
    check(!window.pwned&&!$(".repoChip img"),"a reason became HTML");

    // Tap off and on, and find one more.
    await tap("deploy"); await tap("auth");
    check(on()==="shop,auth"&&chip("deploy"),"after two taps: "+on());
    await input(".streamRepos input[type=search]","tool");
    check(document.querySelectorAll("#streamFound .repoChip").length===12&&$("#streamFound").textContent.includes("2 more"),"too many matches");
    await input(".streamRepos input[type=search]","LONG");
    const enter=new KeyboardEvent("keydown",{key:"Enter",bubbles:true,cancelable:true});
    $(".streamRepos input[type=search]").dispatchEvent(enter);
    await wait(30);
    check(enter.defaultPrevented,"Enter in the search starts it");
    check(!$("#streamFound")&&on().startsWith("shop,auth,long-name-"),"a found one: "+on());
    check($("#streamSheet > section").scrollWidth<=$("#streamSheet > section").clientWidth+1,"a long name overflows");
    await tap("long-name-".repeat(12));

    // Another goal: what you tapped stays, the rest follows the new guess.
    await input("#streamGoal",goal+" too");
    check($("#streamStart").disabled,"starts with the repos of the old goal");
    await until(()=>on()==="auth","the new guess, not "+on());
    await input("#streamGoal",goal);
    await until(()=>on()==="shop,auth","the first guess with your taps, not "+on());

    // A look that failed is forgotten when a later one works, without Retry.
    failLook=true;
    await input("#streamGoal",goal+" too");
    await until(()=>$(".streamRepos .failure"),"the second failure");
    check($("#streamStart").disabled,"starts with the repos of the old goal after a failure");
    await input("#streamGoal",goal);
    await until(()=>!$("#streamStart").disabled&&!$(".streamRepos .failure"),"the first goal again");
    await input("#streamGoal",goal+" too");
    await wait(100);
    check(!$(".streamRepos .failure")&&$("#streamStart").disabled,"an old failure came back");
    await input("#streamGoal",goal);
    await until(()=>on()==="shop,auth"&&!$("#streamStart").disabled,"the chips again, not "+on());

    // Refused: all stays on the screen.
    await click("#streamStart");
    await until(()=>$("#streamForm > fieldset > .failure"),"why it was refused");
    check($("#streamGoal").value===goal&&on()==="shop,auth","lost what you chose");
    await click("#streamStart");
    await until(()=>!$("#streamSheet"),"the sheet closes");
    const sent=starts[1];
    check(starts.length===2&&sent.goal===goal&&sent.repos.join()==="~/dev/shop,~/dev/auth"&&sent.left.join()==="~/dev/deploy"&&sent.harness==="codex","sent "+JSON.stringify(sent));
    check(!localStorage.getItem("streamGoal"),"the goal is still there");

    // Its card goes to the workstream, not to the lead's terminal.
    await until(()=>$(".job a"),"the job");
    check($(".job a").getAttribute("href")==="#w/share-login","the job opens "+$(".job a").getAttribute("href"));
`+mobileEnd, "--window-size=320,640", "--force-prefers-reduced-motion")
}

func TestChangeReposInThePage(t *testing.T) {
	t.Parallel()

	testMobilePage(t, mobileStub+`<script>
const ws="pay-with-vipps";
const stream={name:ws, goal:"Pay with Vipps", status:"active", done:0, repos:["shop","deploy","old"], pieces:[{name:"button", repo:"shop", status:"idle"}]};
state.workstreams=[stream];
const repos=[
  {path:"~/dev/shop", name:"shop", ticked:true, open:"<img src=x onerror=window.pwned=1> (shop)"},
  {path:"~/dev/deploy", name:"deploy", ticked:true},
  {path:"old", name:"old", ticked:true, why:"not in the repos of this machine"},
  {path:"~/dev/ui", name:"ui", why:"shop uses it"},
  {path:"~/dev/auth", name:"auth"},
];
const sent=[], stubFetch=window.fetch;
let failLook=true, refuse="pay-with-vipps has open work in deploy";
window.fetch=async(path,opts)=>{
  if(!path.startsWith("api/workstreams/"))return stubFetch(path,opts);
  if(!path.endsWith("/repos"))return new Response(JSON.stringify({status:"active"}));
  if(path!=="api/workstreams/"+ws+"/repos")return new Response("wrong path "+path,{status:400});
  if(opts.method==="POST"){
    sent.push(JSON.parse(opts.body));
    await new Promise(r=>finishSave=r);
    if(refuse){const why=refuse;refuse="";repos[1].open="roll-out (deploy)";return new Response(why,{status:409});}
    stream.repos=["shop","deploy","ui"];
    return new Response(JSON.stringify({message:"Repos: shop, deploy, ui."}));
  }
  if(failLook){failLook=false;return new Response("the queue: locked",{status:409});}
  return new Response(JSON.stringify({repos}));
};
</script>`, mobileHelpers+`
    const chip=(path)=>$('[data-repo="'+path+'"]');
    const on=()=>[...document.querySelectorAll('.repoChip[aria-pressed="true"]')].map(e=>e.querySelector("strong").textContent).join();
    const tap=async(path)=>{ await until(()=>chip(path),"chip "+path); chip(path).click(); await wait(30); };
    const poll=()=>window.dispatchEvent(new Event("online"));

    // An older hub cannot change them.
    await click(".stream > a");
    await until(()=>$("#pieces"),"the page");
    check($("#workstreamView").textContent.includes("shop, deploy, old")&&!$("#changeRepos"),"the button with an older hub");
    state.changeRepos=true;
    poll();
    await click("#changeRepos");

    // A look that failed can be tried again.
    await until(()=>$("#streamReposSheet .failure"),"why the look failed");
    check($("#streamReposSave").disabled,"saves without a list");
    await click("#streamReposSheet .failure .link");
    await until(()=>on()==="shop,deploy,old","the list, not "+on());
    check(!sent.length,"Retry saved it");
    check($("#streamReposSave").disabled,"saves with no change");
    check(chip("~/dev/ui")&&!chip("~/dev/auth"),"the likely ones only");
    check(chip("~/dev/shop").disabled&&chip("~/dev/shop").textContent.includes("Open work: <img"),"open work: "+chip("~/dev/shop").textContent);
    check(!window.pwned,"a piece became HTML");

    // Off and on again is no change.
    await tap("~/dev/deploy"); await tap("~/dev/deploy");
    check($("#streamReposSave").disabled,"off and on counts as a change");
    await tap("~/dev/deploy"); await tap("~/dev/ui"); await tap("old");
    await click("#streamReposSave");

    // Only a chip with open work looks like it while it saves.
    const border=path=>getComputedStyle(chip(path)).borderTopStyle;
    await until(()=>finishSave,"the save");
    check(chip("~/dev/ui").matches(":disabled"),"the chips can be tapped while it saves");
    check(border("~/dev/ui")==="solid"&&border("~/dev/shop")==="dashed","borders: "+border("~/dev/ui")+", "+border("~/dev/shop"));
    finishSave(); finishSave=undefined;

    // Refused, as deploy got work meanwhile: it is on again, the rest stays.
    await until(()=>$("#streamReposForm > fieldset > .failure"),"why it was refused");
    check(JSON.stringify(sent[0])===JSON.stringify({add:["~/dev/ui"],remove:["~/dev/deploy","old"]}),"sent "+JSON.stringify(sent[0]));
    await until(()=>chip("~/dev/deploy").disabled,"the open work in deploy");
    check(on()==="shop,deploy,ui","after the refusal: "+on());
    check($("#streamReposSheet > section").scrollWidth<=$("#streamReposSheet > section").clientWidth+1,"the sheet overflows");
    await click("#streamReposSave");
    await until(()=>finishSave,"the second save");
    finishSave();
    await until(()=>!$("#streamReposSheet"),"the sheet closes");
    check(JSON.stringify(sent[1])===JSON.stringify({add:["~/dev/ui"],remove:["old"]}),"then sent "+JSON.stringify(sent[1]));
    await until(()=>$("#workstreamView").textContent.includes("shop, deploy, ui"),"the new list");

    // A workstream with no repos has the button too.
    stream.repos=[];
    poll();
    await until(()=>$("#workstreamView").textContent.includes("None yet"),"no repos");
    check($("#changeRepos"),"no button without repos");
`+mobileEnd, "--window-size=320,640", "--force-prefers-reduced-motion")
}

// The page of a workstream has the chat with its lead, and the box to write to
// it under both tabs. The lead's own page can open over it, with the same draft.
func TestLeadChatInThePage(t *testing.T) {
	t.Parallel()

	testMobilePage(t, mobileStub+`<script>
const ws="pay-with-vipps";
const lead={name:ws, repo:"hagos/workstreams", pane:"w1:p1", status:"done", kind:"claude", workstream:ws, lead:true};
state.agents=[lead];
const stream={name:ws, goal:"Pay with Vipps", status:"active", done:0, repos:["shop"], pieces:[{name:"button", repo:"shop", status:"idle"}]};
state.workstreams=[stream];
const plan={status:"active", at:"2026-12-24T10:00:00+01:00", plan:"1. shop: the button"};
const chat={status:"done", reply:"term_a:7", messages:[
  {from:"you", text:"How far is it?"},
  {from:"agent", text:"The button is <img src=x onerror=window.pwned=1> ready. "+"long-word-".repeat(30)},
]};
let chatFail, screens=0;
const stubFetch=window.fetch;
window.fetch=async(path,opts)=>{
  if(path==="api/workstreams/"+ws)return new Response(JSON.stringify(plan));
  if(path.endsWith("/screen"))screens++;
  if(path==="api/agents/w1%3Ap1/messages")return chatFail?new Response(chatFail,{status:404}):new Response(JSON.stringify(chat));
  return stubFetch(path,opts);
};
</script>`, mobileHelpers+`
    const poll=()=>window.dispatchEvent(new Event("online"));
    const said=()=>mobilePosts.filter(([p])=>p==="api/agents/w1%3Ap1/prompt").map(([,b])=>b.text).join("|");
    const seen=()=>mobilePosts.some(([p,b])=>p==="api/agents/w1%3Ap1/seen"&&b.reply==="term_a:7");
    

    // The chat comes first, and the lead's reply counts as seen.
    await click(".stream > a");
    await until(()=>$("#leadMessages .bubble.agent"),"the lead's messages");
    check($("#workstreamView .chatMode input").checked&&!$("#pieces"),"does not open with the chat");
    check(!window.pwned&&!$("#leadMessages img"),"a message became HTML");
    check($("#workstreamView").scrollWidth<=$("#workstreamView").clientWidth+1&&$("#leadMessages").scrollWidth<=$("#leadMessages").clientWidth+1,"the chat overflows");
    check(!$("#keys")&&!$("#shipIt"),"keys and Ship it for the lead");
    await until(seen,"seen");
    check(!screens,"asks for the terminal too");

    // It shows at once. Refused: its bubble says why, and can go again.
    await input("#leadMsg","Do ui first");
    await click(sendButton);
    await until(()=>$("#leadMessages .notSent")?.textContent.includes("Try later"),"why it was refused");
    check(!$("#leadMsg").value&&$("#leadMessages .bubble:last-of-type").textContent.includes("Do ui first"),"the refused message");
    await click("#leadMessages .retrySend");
    await until(()=>$("#leadMessages .onItsWay"),"the second try");
    check(said()==="Do ui first|Do ui first"&&!localStorage.getItem("draft:w1:p1"),"sent "+said());

    // The other tab has the work, with the same box. What you send shows in the chat.
    await click("#workstreamView .workMode");
    await until(()=>$("#pieces"),"the pieces");
    check(!$("#leadMessages")&&$("#workstreamView .workMode").textContent.includes("Work"),"the tab");
    await input("#leadMsg","And the icon");
    await click(sendButton);
    await until(()=>$("#leadMessages"),"the chat after a message");
    check($("#leadMessages").textContent.includes("And the icon"),"the message is not in the chat at once");
    check(said().endsWith("|And the icon"),"sent "+said());

    // The lead's own page has the same draft. Sent there, it is not here any more.
    await click("#workstreamView .workMode");
    await input("#leadMsg","Half a thought");
    await click("#workstreamView .agent");
    await until(()=>$("#msg"),"the lead's page");
    check($("#msg").value==="Half a thought","the draft there: "+$("#msg").value);
    const ids=[...document.querySelectorAll("[id]")].map(e=>e.id);
    check(new Set(ids).size===ids.length,"the same id twice: "+ids.filter((id,i)=>ids.indexOf(id)!==i));
    await click(sendButton);
    await until(()=>!$("#msg").value,"the reply there");
    await click('#agentView [aria-label="Back"]');
    await until(()=>!$("#agentView"),"back");
    check($("#leadMsg").value==="","can send it twice: "+$("#leadMsg").value);

    // Sent, and you left before the hub answered: it is not in the box after.
    await input("#leadMsg","slow reply");
    await click(sendButton);
    await until(()=>finishReply,"the slow message");
    await click("#workstreamView .workMode");
    await click("#workstreamView .agent");
    await until(()=>$("#msg"),"the lead's page again");
    finishReply();
    await until(()=>!$("#msg").value,"the slow message to go");
    await click('#agentView [aria-label="Back"]');
    await until(()=>!$("#agentView"),"back again");
    check($("#leadMsg").value==="","the slow message is still there");
    check($("#workstreamView .workMode input").checked,"the tab changed while you were away");

    // The lead asks something on its screen: its page opens on Terminal, once.
    localStorage.setItem("agentMode","chat");
    chat.status=lead.status="blocked";
    await click("#workstreamView .chatMode");
    await click("#leadMessages .waits");
    await until(()=>$("#screen"),"the terminal");
    check(localStorage.getItem("agentMode")==="chat","changed the tab you chose");
    await click('#agentView [aria-label="Back"]');
    await until(()=>!$("#agentView"),"back from the terminal");
    await click("#workstreamView .workMode");
    await click("#workstreamView .agent");
    await until(()=>$("#agentView #messages"),"the tab you chose");
    await click('#agentView [aria-label="Back"]');
    await until(()=>!$("#agentView"),"back from the chat");

    // A lead that went away, and a new one: the tab stays.
    await click("#workstreamView .chatMode");
    state.agents=[];
    poll();
    await until(()=>$(".noLead")&&!$("#leadMsg"),"no lead");
    state.agents=[{...lead,pane:"w5:p1",status:"idle"}];
    poll();
    await until(()=>$("#leadMsg"),"the new lead");
    check($("#workstreamView .workMode input").checked&&$("#pieces"),"a new lead changed the tab");

    // A plan that waits for your go: the page opens with it, and the chat says so.
    await click('#workstreamView [aria-label="Back"]');
    await until(()=>!$("#workstreamView"),"the list");
    state.agents=[{...lead,status:"idle"}]; chat.status="idle";
    plan.status=stream.status="planning"; stream.go=true; stream.pieces=[];
    poll();
    await until(()=>$(".stream .needsGo"),"the plan in the list");
    await click(".stream > a");
    await until(()=>$("#go")&&!$("#go").disabled,"the plan first");
    check($("#leadMsg")&&$("#workstreamView .workMode").textContent.includes("Plan"),"the box under the plan");
    await click("#workstreamView .chatMode");
    await click(".goNote");
    await until(()=>$("#go"),"the plan from the chat");

    // A hub that cannot read the messages says why, and you can still write.
    chatFail="404 page not found";
    await click("#workstreamView .chatMode");
    await until(()=>$("#leadMessages .placeholder")?.textContent.includes("404 page not found"),"why there are no messages");
    check(!$("#leadMsg").disabled&&!$(".pollNote"),"cannot write to the lead");
`+mobileEnd, "--window-size=320,640", "--force-prefers-reduced-motion")
}
