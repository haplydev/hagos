package phone

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"
)

// Drive the built page on a small phone. Mock fetch in the page so a
// failed start, duplicate submit and retry always happen in that order.
const mobileStub = `<script>
const mobilePosts = [];
let failStart = true;
let finishSave;
let failReply = true;
let finishReply;
const repo = "owner/" + "long-repo-name-".repeat(12);
const agent = {name:"question", repo, pane:"w1:p1@mac", status:"blocked", kind:"codex", pr:"https://example.com", prNumber:52};
const state = {agents:[agent,{name:"test",repo:"other",pane:"w2:p1",status:"working",main:true}],
  repos:[repo,"other"], kinds:["codex","claude-code"], choices:{codex:{models:["gpt"],efforts:["high"]}},
  harness:"codex", machines:["vm-1"], gh:true, jobs:[], loops:[], drafts:[]};
window.fetch = async (path, opts) => {
  const answer = body => new Response(JSON.stringify(body));
  if(opts.method === "POST"){
    mobilePosts.push([path,JSON.parse(opts.body)]);
    if(path==="api/start" && failStart){failStart=false;return new Response("Try later",{status:503})}
    if(path==="api/drafts" && !finishSave){
      await new Promise(r=>finishSave=r);
      return new Response("Try later",{status:503});
    }
    if(path.endsWith("/prompt") && failReply){failReply=false;return new Response("Try later",{status:503})}
    if(path.endsWith("/prompt")&&mobilePosts.at(-1)[1].text==="slow reply")await new Promise(r=>finishReply=r);
    return answer({message:"ok"});
  }
  if(path==="api/state")return answer(state);
  if(path==="api/merged")return answer({prs:[]});
  if(path==="api/issues/counts")return answer({repos:[{repo,open:2}]});
  if(path.startsWith("api/issues?"))return answer({issues:[{number:18,title:"Fix <img> styles",pane:agent.pane},{number:19,title:"Fix another"}]});
  if(path.endsWith("/screen"))return answer({lines:[{runs:[{t:"ready"}]}]});
  if(path.endsWith("/pr"))return answer({title:"Review",number:52,html:"<p>Hello</p>"});
  if(path.endsWith("/commands"))return answer({commands:[{name:"plan",about:"Make a plan"}]});
  return new Response("Unexpected request",{status:400});
};
</script>`

const mobileHelpers = `<script>
(async () => {
  const $ = s => document.querySelector(s);
  const wait = ms => new Promise(r => setTimeout(r,ms));
  // The open list of actions, or question.
  const choice = "[data-dmk-modal][data-open]:not(.sheet)";
  // The send button of the topmost reply box, and the button to the newest text.
  const sendButton = ".reply [aria-label=Send]:not([inert] *)";
  const latest = ".latest:not([inert])";
  const check = (ok,what) => { if(!ok) throw new Error(what); };
  const until = async (fn,what) => {
    for(let i=0;i<150;i++){ if(fn())return; await wait(20); }
    throw new Error("Timed out waiting for "+what);
  };
  // Chrome's clock here runs ahead of real work, like reading a photo or a
  // video. So for that, wait with requests to the server: they take real time.
  const untilReal = async (fn,what) => {
    for(let i=0;i<3000;i++){
      if(fn())return;
      await new Promise(done => {
        const real = new XMLHttpRequest();
        real.onloadend = done;
        real.open("GET", "/analytics.js");
        real.send();
      });
    }
    throw new Error("Timed out waiting for "+what);
  };
  const input = async (s,value) => {
    const el=$(s);
    Object.getOwnPropertyDescriptor(Object.getPrototypeOf(el),"value").set.call(el,value);
    el.dispatchEvent(new Event(el.tagName==="SELECT"?"change":"input",{bubbles:true}));
    await wait(10);
  };
  const click = async s => {
    await until(()=>$(s)&&!$(s).disabled&&$(s).ariaDisabled!=="true",s);
    $(s).click();await wait(30);
  };
  const result=document.createElement("pre");
  result.id="mobile-result";
  try{`

const mobileCheck = mobileHelpers + `
    await until(()=>$(".agent"),"agents");
    check($("#agentCount").textContent==="1","main checkout counted");
    // Before the first real tap Chrome blocks vibrate and logs a warning.
    const buzzes=[];let tapped=false;
    navigator.vibrate=(ms)=>{buzzes.push(ms);return true;};
    Object.defineProperty(navigator,"userActivation",{configurable:true,get:()=>({hasBeenActive:tapped,isActive:false})});
    await click(".filters .blockedFilter");
    check(buzzes.length===0,"vibrate ran before the first tap");
    check(document.querySelectorAll(".agent").length===1&&$(".agent:has(.status.blocked)"),"blocked filter");
    check($(".filters").getAttribute("role")==="radiogroup"&&$(".filters .blockedFilter input[type=radio]").checked&&document.querySelectorAll(".filters input:checked").length===1,"filters are not one radio group");
    await click(".toggle");
    check($(".toggle").ariaExpanded==="false","cannot collapse a filtered group");
    tapped=true;
    await click(".filters .allFilter");
    check(buzzes.join()==="4","a filter tap after a tap vibrated "+JSON.stringify(buzzes));
    await click('[aria-label="Search agents"]');
    await input(".search input","wont-match");
    check(!$(".agent"),"search did not filter");
    await click('[aria-label="Close search"]');
    check(!$("#task")&&$(".composeShortcut"),"composer should start closed behind floating button");
    await click(".composeShortcut");
    check(!!$("#composeSheet")?.matches("[data-open]")&&document.activeElement===$("#task"),"compose button did not open and focus composer sheet");
    check($("#task").placeholder.startsWith("Describe the outcome"),"missing outcome prompt");
    await input("#task","Ship me");
    await input("#repo",repo);
    await click("#tuneBtn");
    await input("#model","gpt"); await input("#effort","high"); await input("#machine","vm-1");
    await click("#ship");
    const draftCanvas=document.createElement("canvas");
    draftCanvas.width=3; draftCanvas.height=2;
    const draftBytes=Uint8Array.from(atob(draftCanvas.toDataURL().split(",")[1]),c=>c.charCodeAt(0));
    const draftClip=new DataTransfer();
    draftClip.items.add(new File([draftBytes],"shot.png",{type:"image/png"}));
    $("#task").dispatchEvent(new ClipboardEvent("paste",{clipboardData:draftClip,bubbles:true,cancelable:true}));
    await until(()=>$("#taskPhotos button"),"composer photo");
    await click("#composeSheet > header > button:first-of-type");
    check(!$("#composeSheet")&&$(".composeShortcut[aria-label='New work, with a draft']"),"closing composer lost draft indicator");
    await click(".composeShortcut");
    check($("#task").value==="Ship me"&&$("#repo").value===repo&&$("#taskPhotos button"),"reopening composer lost text, repo or photo");
    await click("#tuneBtn");
    check($("#model").value==="gpt"&&$("#effort").value==="high"&&$("#machine").value==="vm-1"&&$("#ship").checked,"reopening composer lost tuning picks");
    await click("#taskPhotos button");
    await until(()=>!$("#taskPhotos"),"removed composer photo");
    for(const sel of ["#home",".wrap","[data-list-group]","#composeSheet > section",".tools",".fields"]){
      const el=$(sel);check(el.scrollWidth<=el.clientWidth+1,"horizontal overflow "+sel);
    }
    const isBuildButton=el=>el?.textContent==="Build"&&!el.querySelector("svg");
    check(isBuildButton($("#start")),"expected a text-only Build button");
    const save=$("#saveDraft").getBoundingClientRect(), build=$("#start").getBoundingClientRect();
    check(save.height>=44&&build.height>=44&&save.top===build.top&&save.right<build.left,"crowded Save draft and Build buttons");
    $("#new").requestSubmit();$("#new").requestSubmit();
    await wait(100);
    check(mobilePosts.length===1&&$("#task").value==="Ship me"&&!$("#start").disabled,"failed start lost text or submitted twice");
    await click("#start");
    await until(()=>!$("#composeSheet"),"retry to finish");
    check(!$(".composeShortcut[aria-label='New work, with a draft']"),"draft indicator remained after submit");
    const start=mobilePosts[1][1];
    check(start.text==="Ship me"&&start.repo===repo&&start.ship&&start.model==="gpt"&&start.effort==="high"&&start.machine==="vm-1","wrong options "+JSON.stringify(start));
    await click(".composeShortcut");
    await click("#issues");
    await click("#issuesRepos a");
    await click('[data-issue="19"]');
    check($("#startTask").value.trim()==="#19","wrong issue");
    check(isBuildButton($("#startGo"))&&!$("#startSheet #saveDraft"),"issue composer actions");
    check($("#startSheet .summary")?.textContent==="gpt · high · on vm-1 · PR","issue composer lost the picks: "+$("#startSheet .summary")?.textContent);
    await click("#startSheet > header > button:first-of-type");
    await click("#issuesList a[href^='#a/']");
    await until(()=>$("#screen")?.textContent.includes("ready"),"screen");
    await input("#msg","/src/x");
    await click("#slash");
    await click(choice+" section button:nth-child(2)");
    check($("#msg").value==="/plan /src/x","command ate a path");
    const enter = options => $("#msg").dispatchEvent(new KeyboardEvent("keydown",{key:"Enter",bubbles:true,cancelable:true,...options}));
    const beforeEnter=mobilePosts.length;
    check(enter({shiftKey:true})&&enter({isComposing:true})&&mobilePosts.length===beforeEnter,"intercepted newline or composition");
    check(!enter()&&mobilePosts.at(-1)[0].endsWith("/prompt"),"Enter didn't send the reply");
    await until(()=>document.body.innerText.includes("Try later"),"why the reply failed");
    await until(()=>$("#msg").value==="/plan /src/x"&&$(sendButton).ariaDisabled!=="true","the text of a failed reply in the box again");
    await click('#aLink a[href$="/pr"]');
    await until(()=>$("#prText")?.textContent==="Hello","PR");
    await click('#prView [aria-label="Back"]');
    await until(()=>!$("#prView"),"back to terminal");
    check(document.querySelectorAll("#agentView").length===1&&!$("#agentView").closest("[inert]")&&$("#msg").value==="/plan /src/x","back left a duplicate terminal or dropped reply");
    await click(sendButton);
    await until(()=>!$("#msg").value,"reply");
    await click(".keyboardToggle");
    check($(".keyboardToggle").ariaExpanded==="true","keypad did not expand");
    await click('[data-key="shift+left"]');
    const [path,body]=mobilePosts.at(-1);
    check(path==="api/agents/w1%3Ap1%40mac/keys"&&body.keys[0]==="shift+left","wrong remote key");
    // Paste an actual image, with no text. The agent gets JPEG bytes.
    const canvas=document.createElement("canvas");
    canvas.width=3; canvas.height=2;
    const bytes=Uint8Array.from(atob(canvas.toDataURL().split(",")[1]),c=>c.charCodeAt(0));
    const clip=new DataTransfer();
    clip.items.add(new File([bytes],"screenshot.png",{type:"image/png"}));
    clip.items.add(new File([bytes],"screenshot.png",{type:"image/png"}));
    $("#msg").dispatchEvent(new ClipboardEvent("paste",{clipboardData:clip,bubbles:true,cancelable:true}));
    // Even identical photos have separate controls. Removing one should
    // leave the other in place, with its keyboard focus intact.
    await until(()=>$("#msgPhotos button:nth-child(2)"),"photos");
    const secondPhoto=$("#msgPhotos button:nth-child(2)");
    secondPhoto.focus();
    await click("#msgPhotos button");
    check(document.activeElement===secondPhoto&&secondPhoto.ariaLabel==="Remove photo 1","lost remaining photo focus");
    await click(sendButton);
    const reply=mobilePosts.at(-1)[1];
    check(!reply.text&&reply.photos?.length===1&&reply.photos[0].data.startsWith("/9j/")&&!$("#msgPhotos"),"photo-only reply");
    await click('#agentView [aria-label="Back"]');
    await until(()=>!$("#agentView")&&$("#issuesList"),"back to issues");
    await click('#projectView [aria-label="Back"]');
    await until(()=>!$("#issuesList")&&$("#issuesRepos"),"back to repos");
    await click('#issuesView [aria-label="Back"]');
    await until(()=>!$("#issuesView")&&!$("#home").closest("[inert]"),"home");
    // A draft can disappear from the next state poll while we edit it.
    // The replacement belongs to its original repo, even if the picker
    // has since changed. A fresh idea must not inherit that repo.
    state.drafts = [{id:7, text:"first idea", repo:"other"}];
    window.dispatchEvent(new Event("online"));
    await click('[data-draft="7"]');
    await input("#repo",repo);
    await input("#task","edited idea");
    state.drafts = [];
    window.dispatchEvent(new Event("online"));
    await until(()=>!$("#draftsWrap"),"draft removed on another device");
    const beforeFailure=mobilePosts.length;
    $("#saveDraft").click();$("#start").click();
    await until(()=>finishSave&&$("#saveDraft").disabled&&$("#start").disabled,"both actions disabled during save");
    finishSave();
    await until(()=>!$("#saveDraft").disabled&&!$("#start").disabled,"retry after failed save");
    check(mobilePosts.length===beforeFailure+1&&mobilePosts.at(-1)[0]==="api/drafts"&&$("#task").value==="edited idea","failed save lost text or started work");
    const beforeSave=mobilePosts.length;
    await click("#saveDraft");
    await until(()=>!$("#composeSheet"),"replacement draft");
    const [url, replacement]=mobilePosts.at(-1);
    check(mobilePosts.length===beforeSave+1&&url==="api/drafts"&&replacement.text==="edited idea"&&replacement.repo==="other","lost draft repo after poll");
    await click(".composeShortcut");
    await input("#task","new idea");
    await click("#saveDraft");
    await until(()=>!$("#composeSheet"),"fresh draft");
    check(mobilePosts.at(-1)[1].text==="new idea"&&!mobilePosts.at(-1)[1].repo,"fresh draft inherited a repo");
    // No configured loops. Pick a shared template and a repo with no
    // agents, cancel the confirmation, then run it once.
    const beforeLoop=mobilePosts.length;
    state.loopTemplates=["audit","build","deps","lint","review","scan","test","check-the-long-template-name"];
    state.repos.push("me/empty");
    window.dispatchEvent(new Event("online"));
    await click(".filters .loopsFilter");
    await until(()=>$("[data-template=audit]"),"shared templates");
    await click(".templates [aria-expanded=false]");
    check(document.querySelectorAll("[data-template]").length===8,"missing templates");
    await click(".templates [aria-expanded=true]");
    await click('[aria-label="Search loops"]');
    await input(".search input","long-template");
    check(!$("[data-template=audit]")&&!$("#agents .empty"),"template search");
    const template="[data-template=check-the-long-template-name]";
    check($(template).scrollWidth<=$(template).clientWidth+1,"template overflow");
    await click(template);
    await click(choice+" section button:nth-child(3)");
    await until(()=>$("#onceSheet"),"run once sheet");
    check($("#onceSheet").textContent.includes("me/empty")&&$("#onceSheet").textContent.includes("tokens"),"missing target or cost");
    check($("#onceHarness").value===""&&!$("#onceModel"),"run once must start with the loop's own harness");
    await click("#onceSheet > header > button:first-of-type");
    check(mobilePosts.length===beforeLoop,"cancel started a loop");
    await click(template);
    await click(choice+" section button:nth-child(3)");
    await until(()=>$("#onceSheet"),"run once sheet");
    $("#onceGo").click();$("#onceGo")?.click();
    await until(()=>mobilePosts.length>beforeLoop,"one-off run");
    await until(()=>!$("#onceSheet"),"run once sheet closed");
    const [oncePath,once]=mobilePosts.at(-1);
    check(mobilePosts.length===beforeLoop+1&&oncePath==="api/loops/once"&&once.repo==="me/empty"&&once.name==="check-the-long-template-name"&&once.template===true&&!("harness" in once),"wrong one-off "+JSON.stringify(mobilePosts.slice(beforeLoop)));
    // A harness and model you pick go with the run.
    await click(template);
    await click(choice+" section button:nth-child(3)");
    await until(()=>$("#onceSheet"),"run once sheet");
    await input("#onceHarness","codex");
    await input("#onceModel","gpt");
    await click("#onceGo");
    await until(()=>mobilePosts.length>beforeLoop+1,"one-off run with a harness");
    const picked=mobilePosts.at(-1)[1];
    check(picked.harness==="codex"&&picked.model==="gpt"&&picked.template===true,"wrong picks "+JSON.stringify(picked));
    await click('[aria-label="Close search"]');
    // The same template stays available when a loop is on. With one
    // repo we go straight to confirmation. Run now remains separate.
    state.repos=["me/empty"];
    state.loops=[{key:"empty/audit",repo:"empty",owner:"me/empty",name:"audit",on:true,can_run:true,schedule:"every 1h"}];
    window.dispatchEvent(new Event("online"));
    await click(".repoHead .toggle");
    await until(()=>$("[data-loop-act=run]"),"configured loop");
    await click("[data-template=audit]");
    await until(()=>$("#onceSheet"),"single-repo run once sheet");
    check($("#onceSheet").textContent.includes("me/empty")&&$("#onceGo").textContent==="Run once","wrong single-repo confirmation");
    await click("#onceSheet > header > button:first-of-type");
    await click("[data-loop-act=run]");
    // An older hub ignores options on Run now. Only offer its own agent.
    check(!$("#onceHarness")&&$("#onceGo").textContent==="Run now","choices on an older hub");
    await click("#onceGo");
    check(mobilePosts.length===beforeLoop+3&&mobilePosts.at(-1)[0]==="api/loops/empty/audit/run"&&!("harness" in mobilePosts.at(-1)[1]),"Run now must still use the scheduler");
    await click(".filters .allFilter");
    await click(".agent:has(.status.working)");
    await click('[data-key="esc"]');
    check($(choice)?.textContent.includes("Interrupt"),"no interrupt warning");
    await click(choice+" > header button");
    await click("#more");
    check(!$("#shipIt")&&!$(choice+" section").textContent.includes("Destroy"),"destructive actions for main");
    await click(choice+" > header button");
    await input("#msg","slow reply");
    await click(sendButton);
    await click('#agentView [aria-label="Back"]');
    await until(()=>!$("#agentView"),"back while sending");
    await click(".agent:has(.status.working)");
    check($(sendButton).ariaDisabled==="true","duplicate submit allowed after returning to the pane");
    await input("#msg","my next reply");
    finishReply();
    await until(()=>$(sendButton).ariaDisabled!=="true","send to finish");
    check($("#msg").value==="my next reply"&&localStorage.getItem("draft:w2:p1")==="my next reply","old send lost the next draft");
    // Escape closes an open sheet first. It waits for an IME, leaves the field, then the page.
    const esc = (el,options) => el.dispatchEvent(new KeyboardEvent("keydown",{key:"Escape",bubbles:true,cancelable:true,...options}));
    await click("#more");
    esc($(choice+" section button"));
    await until(()=>!$(choice),"Escape to close the sheet");
    await wait(100);
    check($("#agentView"),"Escape in a sheet closed the page");
    $("#msg").focus();
    esc($("#msg"),{isComposing:true});
    check(document.activeElement===$("#msg"),"Escape for the IME left the field");
    esc($("#msg"));
    check(document.activeElement!==$("#msg")&&$("#agentView"),"Escape in the field did not just leave it");
    esc(document.body);
    await until(()=>!$("#agentView"),"Escape to close the page");
    // A repo can start more work while its completed agents stay in the list.
    const archive="archive/"+repo;
    state.agents.push({name:"finished",repo:archive,pane:"w3:p1",status:"done"});
    state.loops=[{key:"daily",name:"daily",repo:"reports",unread:1},{key:"run",name:"run",repo:"jobs",busy:1},{key:"here",name:"here",repo}];
    window.dispatchEvent(new Event("online"));
    await until(()=>$(".counts .done"),"completed work");
    const done=$(".counts .done");
    const dot=getComputedStyle(done,"::before");
    check(parseFloat(dot.width)>=11&&dot.width===dot.height,"small or distorted Done dot");
    check(dot.backgroundColor!==getComputedStyle(done).color,"Done dot still uses the darker count color");
    const nameColor=el=>getComputedStyle(el.closest(".group").querySelector(".repoName")).color;
    const active=nameColor($(".agent:has(.status.blocked)"));
    check(nameColor(done)!==active,"finished repo as prominent as one needing attention");
    await click(".filters .loopsFilter");
    const repoName=name=>[...document.querySelectorAll(".repoHead .repoName")].find(el=>el.textContent===name);
    check(nameColor($(".counts .unread"))===active&&nameColor(repoName("jobs"))===active,"unread or running loop dimmed");
    await click(".filters .allFilter");
    state.agents.push({name:"next",repo:archive,pane:"w3:p2",status:"working"});
    window.dispatchEvent(new Event("online"));
    await until(()=>$(".counts .working"),"new work");
    check(nameColor($(".counts .done"))===active,"new work left the repo dimmed");
    check($(".counts .working").offsetTop===$(".counts .done").offsetTop,"long name squeezed two counts onto separate lines");

    // A scripted click can't hold :active. Use focus to exercise the
    // pressed styles on the target and its ancestors.
    const css=$("style");
    css.textContent=css.textContent.replaceAll(":active",":focus-within")+"*{transition:none!important}";
    const loop=$(".loop"),loopBody=$(".loopBody"),row=$(".agent");
    const background=el=>getComputedStyle(el).backgroundColor;
    const idle=background(loop);
    row.focus();
    const pressed=background(row);
    loopBody.focus();
    check(pressed!==idle&&background(loop)===pressed,"loop highlight doesn't fill the row like an agent");
    loop.scrollIntoView({block:"center"});
    const at=loop.getBoundingClientRect();
    const under=document.elementsFromPoint(at.left+3,at.top+at.height/2);
    check(under.find(el=>loop.contains(el))===loopBody,"a tap at the edge of the loop does not open it");
    await click(".loopBody");
    loop.querySelector("[data-loop-act]").focus();
    check(background(loop)===idle,"loop action highlighted the whole row");
` + mobileEnd

const mobileEnd = `
    result.textContent="ok";
  }catch(e){result.textContent=String(e)+" at "+location.hash}
  document.body.append(result);
})();
</script>`

func TestMobileWorkAndNavigation(t *testing.T) {
	testMobilePage(t, mobileStub, mobileCheck, "--window-size=320,640", "--force-prefers-reduced-motion")
}

// The box for new work has the same options from a repo as from the
// compose button.
func TestMobileRepoWorkOptions(t *testing.T) {
	testMobilePage(t, mobileStub, mobileHelpers+`
    failStart=false;
    const labels=box=>[...document.querySelectorAll(box+" .fields label")].map(l=>l.textContent).join();
    await click(".composeShortcut");
    await click("#tuneBtn");
    const all=labels("#composeSheet");
    check(all.includes("Open a PR when done")&&!$("#ship").checked,"wrong options from the compose button: "+all);
    await click("#composeSheet > header > button:first-of-type");

    await click(".add");
    await click("#startTuneBtn");
    check(labels("#startSheet")===all,"other options from a repo: "+labels("#startSheet"));
    check(!$("#startShip").checked,"PR is on before you pick it");
    const fields=$("#startSheet .fields");
    check(fields.scrollWidth<=fields.clientWidth+1,"horizontal overflow");

    // Closing the box forgets a pick, as with the harness and model.
    await click("#startShip");
    await click("#startSheet > header > button:first-of-type");
    await click(".add");
    check(!$("#startSheet .summary"),"a closed box kept its pick");

    await click("#startTuneBtn");
    await click("#startShip");
    await input("#startTask","Ship from a repo");
    await click("#startGo");
    await until(()=>!$("#startSheet"),"start from a repo");
    const [path,sent]=mobilePosts.at(-1);
    check(path==="api/start"&&sent.repo==="other"&&sent.ship===true,"wrong start "+JSON.stringify(sent));

    // Both boxes start with the last pick, and it can be turned off.
    await click(".composeShortcut");
    check($("#composeSheet .summary")?.textContent==="PR","the compose button lost the pick");
    await click("#composeSheet > header > button:first-of-type");
    await click(".add");
    check($("#startSheet .summary")?.textContent==="PR","the repo lost the pick");
    await click("#startSheet .summary");
    await click("#startShip");
    await input("#startTask","No PR");
    await click("#startGo");
    await until(()=>!$("#startSheet"),"start without a PR");
    check(mobilePosts.at(-1)[1].ship===false,"PR stayed on");
`+mobileEnd, "--window-size=320,640", "--force-prefers-reduced-motion")
}

// slides lists the page slides of the stack, like "push" or "pop". A new
// page mounts with its slide, so a push shows when the slide ends.
const slideLog = `
const slides = [];
new MutationObserver(records => {
  for (const r of records) {
    const slide = r.oldValue || r.target.dataset.slide;
    if (slide) slides.push(slide);
  }
}).observe($(".navigation"), {subtree: true, attributeFilter: ["data-slide"], attributeOldValue: true});
`

// Synthetic pointer events have no hardware pointer for Chrome to capture.
const edgeDrag = `
Element.prototype.setPointerCapture = () => {};
function drag(page, end) {
  const pointer = (type, clientX) => page.dispatchEvent(new PointerEvent(type, {
    pointerType: "touch", isPrimary: true, pointerId: 1, clientX, clientY: 100, bubbles: true, cancelable: true,
  }));
  pointer("pointerdown", 5);
  pointer("pointermove", 145);
  const moved = page.getBoundingClientRect().left > 100;
  pointer(end, 145);
  return moved;
}
`

func TestMobileNestedSwipeBack(t *testing.T) {
	const stub = mobileStub + `<script>
window.webkit = {messageHandlers: {hagos: {postMessage: async () => ({version: 1, features: []})}}};
const fetchMobile = window.fetch;
window.fetch = async (path, opts) => {
  if (path !== "api/issues/counts") return fetchMobile(path, opts);
  const repos = Array.from({length: 30}, (_, i) => ({repo:"owner/project-"+i, open:1}));
  repos.push({repo, open:2});
  return new Response(JSON.stringify({repos}));
};
</script>`
	const check = mobileHelpers + edgeDrag + slideLog + `
    await click(".composeShortcut");
    await click("#issues");
    await until(() => $("#issuesRepos"), "issues overview");
    check(slides.join() === "push", "the app did not slide in Issues: " + slides);
    // The page scrolls in its view of the stack.
    const overview = $("#issuesView").parentElement;
    await input("#issuesBody input", "owner");
    overview.scrollTop = 300;
    await click("#issuesRepos a:last-child");
    await until(() => $("#issuesList"), "project");
    const project = $("#issuesList").closest(".page");
    const visible = el => el.checkVisibility({opacityProperty: true, visibilityProperty: true});
    check(overview.isConnected && overview.closest("[inert]") && visible(overview), "missing Issues behind project");
    check(!visible($("#home")), "dashboard showing through Issues");
    check(drag(project, "pointercancel"), "project did not follow the drag");
    check(project.getBoundingClientRect().left === 0 && location.hash.startsWith("#issues/"), "cancel popped project");
    await click("#issuesList a[href^='#a/']");
    await click('#aLink a[href$="/pr"]');
    await until(() => $("#prView"), "PR");
    check(project.isConnected && overview.isConnected && visible($("#agentView")), "lost a parent under PR");
    for (const [page, parent] of [[$("#prView"), $("#agentView")], [$("#agentView"), project], [project, overview]]) {
      check(visible(parent) && parent.closest("[inert]"), "wrong page behind " + page.id);
      check(drag(page, "pointerup"), "no swipe on " + page.id);
      await until(() => !page.isConnected, "pop " + page.id);
      check(parent.isConnected && !parent.closest("[inert]"), "remounted or skipped parent of " + page.id);
    }
    check(location.hash === "#issues" && overview.scrollTop === 300 && $("#issuesBody input").value === "owner", "lost overview state");
    history.forward();
    await until(() => $("#issuesList"), "browser Forward to project");
    check(overview.isConnected && overview.closest("[inert]"), "Forward lost overview");
    history.back();
    await until(() => !$("#issuesList"), "browser Back to overview");
    await click('#issuesView [aria-label="Back"]');
    await until(() => !$("#issuesView"), "home");

    // A project opened straight from its repo has no overview behind it.
    await click("#agents .add");
    await click(".repoIssues");
    await until(() => $("#issuesList"), "direct project");
    check(!$("#issuesRepos") && visible($("#home")), "invented an overview for a direct link");
    await click('#projectView [aria-label="Back"]');
    await until(() => !location.hash && !$("#issuesList"), "direct project to home");

    // An external PR link has no recorded parent. Its fallback is the terminal.
    const terminalHash = "#a/" + encodeURIComponent(agent.pane);
    location.hash = terminalHash + "/pr";
    await until(() => $("#prView"), "PR deep link");
    const terminal = $("#agentView");
    check(visible(terminal) && drag($("#prView"), "pointerup"), "missing terminal behind PR");
    await until(() => !$("#prView"), "swipe from deep link");
    check(terminal.isConnected && location.hash === terminalHash, "deep link replaced terminal");
    await click('#agentView [aria-label="Back"]');
    await until(() => !location.hash && !$("#agentView"), "deep link to home");
` + mobileEnd
	testMobilePage(t, stub, check, "--window-size=390,844", "--force-prefers-reduced-motion")
}

func TestMobileBackHistory(t *testing.T) {
	testMobilePage(t, mobileStub, mobileHelpers+edgeDrag+slideLog+`
    await click(".composeShortcut");
    await click("#issues");
    await click("#issuesRepos a");
    await until(() => $("#projectView"), "project");
    check(!drag($("#projectView"), "pointercancel"), "intercepted native browser gesture");

    // The browser may ignore a traversal. Don't pop twice while waiting,
    // and allow another attempt if no popstate ever arrives.
    const back = history.back.bind(history);
    let calls = 0;
    history.back = () => { calls++; };
    $('#projectView [aria-label="Back"]').click();
    $('#projectView [aria-label="Back"]').click();
    check(calls === 1, "duplicate Back requests");
    await wait(1800);
    history.back = back;
    await click('#projectView [aria-label="Back"]');
    await until(() => location.hash === "#issues", "retry after blocked Back");
    document.body.dispatchEvent(new KeyboardEvent("keydown", {key:"Escape", bubbles:true, cancelable:true}));
    await until(() => !location.hash, "Escape to dashboard");
    // The browser animates its own Back gesture.
    check(!slides.length, "slid pages in a browser: " + slides);
`+mobileEnd, "--window-size=390,844")
}

// A merged PR has a button that starts new work from it, in its repo here.
func TestMobileFollowUp(t *testing.T) {
	const stub = mobileStub + `<script>
state.machines = [];
const origFetch = window.fetch;
window.fetch = async (path, opts) => {
  if (path.startsWith("api/merged")) {
    const pr = {title: "Tabs <b>stay</b> where they are", repo: "acme/other", additions: 1200, deletions: 400, mergedAt: new Date().toISOString()};
    return new Response(JSON.stringify({prs: [
      {...pr, number: 399, url: "https://github.com/acme/other/pull/399", checkout: "other"},
      {...pr, number: 12, url: "https://github.com/acme/gone/pull/12"},
    ]}));
  }
  return origFetch(path, opts);
};
</script>`
	testMobilePage(t, stub, mobileHelpers+`
    await until(() => $("#mergedWrap .merge"), "merged PRs");
    const rows = [...document.querySelectorAll("#mergedWrap .merge")];
    check(rows.length === 2 && rows[0].querySelector("a").href.endsWith("/other/pull/399"), "a row does not open its PR");
    check(!rows[1].querySelector("button"), "a button for a repo that is not here");
    check(rows[0].scrollWidth <= rows[0].clientWidth + 1, "a row is too wide");

    // The task box says what it follows, and keeps its text with the PR.
    await click('[data-follow="399"]');
    const sheet = $("#startSheet");
    check(sheet.textContent.includes("Follow up on #399") && sheet.textContent.includes("other · Tabs <b>stay</b>"), "wrong sheet: " + sheet.textContent);
    check(!location.hash && document.activeElement === $("#startTask"), "the box has no focus");
    await input("#startTask", "the comments are lost");
    await click("#startSheet > header > button:first-of-type");
    await click(".add");
    check($("#startTask").value === "", "other work in the repo got the text");
    await click("#startSheet > header > button:first-of-type");
    await click('[data-follow="399"]');
    check($("#startTask").value === "the comments are lost", "closing the box lost the text");

    // A start that fails keeps it too.
    await click("#startTuneBtn");
    await input("#startModel", "gpt");
    await click("#startGo");
    await until(() => $("#startSheet").textContent.includes("Try later"), "the error");
    await click("#startGo");
    await until(() => !$("#startSheet"), "the start");
    const [path, sent] = mobilePosts.at(-1);
    check(path === "api/start" && sent.repo === "other" && sent.text === "the comments are lost" &&
      sent.follow_up === "https://github.com/acme/other/pull/399", "wrong start " + JSON.stringify(sent));

    // Reuse opens it as a follow-up again, with its picks, and leaves the
    // text and photos you have not sent, also when you change and send it.
    await click('[data-follow="399"]');
    await input("#startTask", "not sent");
    const canvas = document.createElement("canvas");
    const bytes = Uint8Array.from(atob(canvas.toDataURL().split(",")[1]), c => c.charCodeAt(0));
    const clip = new DataTransfer();
    clip.items.add(new File([bytes], "shot.png", {type: "image/png"}));
    $("#startTask").dispatchEvent(new ClipboardEvent("paste", {clipboardData: clip, bubbles: true, cancelable: true}));
    await until(() => $("#startPhotos button"), "the photo");
    await click("#startSheet > header > button:first-of-type");
    await click(".composeShortcut");
    await input("#task", "something else");
    await click("#tuneBtn");
    await input("#model", "");
    await click("#reuse");
    await until(() => $(choice+" section button"), "the earlier tasks");
    check($(choice+" section button").textContent.includes("follow-up on #399"), "the list does not say it is a follow-up");
    await click(choice+" section button");
    await until(() => $("#startSheet"), "the follow-up again");
    check(!$("#composeSheet") && $("#startSheet").textContent.includes("Follow up on #399") && $("#startTask").value === "the comments are lost", "reuse lost the PR");
    check($("#startSheet .summary")?.textContent === "gpt", "reuse lost the model: " + $("#startSheet .summary")?.textContent);
    check(!$("#startPhotos"), "reuse took the photo for this PR");
    await input("#startTask", "the comments are still lost");
    await click("#startGo");
    await until(() => !$("#startSheet"), "the start again");
    const again = mobilePosts.at(-1)[1];
    check(again.text === "the comments are still lost" && again.follow_up === sent.follow_up && !again.photos, "wrong start again " + JSON.stringify(again));
    await click('[data-follow="399"]');
    check($("#startTask").value === "not sent" && $("#startPhotos button"), "reuse took the text or photo for this PR");
    await click("#startSheet > header > button:first-of-type");
    await click(".composeShortcut");
    check($("#task").value === "something else", "reuse took your other text");

    // Normal work follows nothing.
    $("#new").requestSubmit();
    await until(() => !$("#composeSheet"), "a normal start");
    check(!("follow_up" in mobilePosts.at(-1)[1]), "normal work follows a PR");
`+mobileEnd, "--window-size=320,640", "--force-prefers-reduced-motion")
}

const sheetDrag = `
  function dragSheet(target, end = "pointerup") {
    const finger = (type, y) => target.dispatchEvent(new PointerEvent(type, {
      pointerId: 1, isPrimary: true, pointerType: "touch", clientX: 160, clientY: y, bubbles: true, cancelable: true,
    }));
    finger("pointerdown", 200);
    finger("pointermove", 260);
    finger("pointermove", 600);
    finger(end, 600);
  }
`

func TestMobilePolishAndGestures(t *testing.T) {
	const stub = mobileStub + `<script>
localStorage.setItem("theme", "dark");
state.repoDirs = ["~/dev"];
state.drafts = [{id: 1, text: "Check alignment", repo: "other", created: new Date().toISOString()}];
state.loops = [{key: "other/audit", repo: "other", owner: "other", name: "audit", on: true, can_run: true, schedule: "daily"}];
const origFetch = window.fetch;
window.fetch = async (path, opts) => {
  if (path.startsWith("api/merged")) {
    return new Response(JSON.stringify({
      prs: [{title: "Merged PR", number: 10, url: "https://example.com/10", repo: "other", additions: 12, deletions: 4, mergedAt: new Date().toISOString()}],
      next: "cursor-2",
    }));
  }
  return origFetch(path, opts);
};
</script>`
	const check = mobileHelpers + sheetDrag + `
    await until(() => $(".agent") && $(".loop"), "agents and loops");

    // 1. Dark mode @devmoods/ui form controls use dark surface tokens, not pure black,
    //    and multiline sheet fields disable the desktop resize handle.
    await click(".composeShortcut");
    await click("#tuneBtn");
    const selectBg = getComputedStyle($("#kind")).backgroundColor;
    check(selectBg !== "rgb(0, 0, 0)", "dark select fell back to pure black: " + selectBg);
    await click("#newRepo");
    await until(() => $("#repoTask") && !$("#composeSheet"), "new repo sheet");
    check(getComputedStyle($("#repoTask")).resize === "none", "sheet textarea still resizable");
    check(getComputedStyle($("#repoTask")).backgroundColor !== "rgb(0, 0, 0)", "dark textarea fell back to pure black");

    // 2. A drag down in the sheet closes it, but not when it is cancelled or
    //    starts on a field.
    const body = $("#repoSheet > section");
    dragSheet($("#repoName"));
    await wait(100);
    check($("#repoSheet")?.matches("[data-open]"), "drag on input closed the sheet");

    dragSheet(body, "pointercancel");
    await wait(100);
    check($("#repoSheet")?.matches("[data-open]"), "cancelled sheet drag closed the sheet");

    dragSheet(body);
    await until(() => !$("#repoSheet"), "body drag did not close sheet");

    // 3. Action sheet options do not overflow a 320px sheet body and do not shrink on press.
    await click('#home header [aria-label="More"]');
    await until(() => $(choice+" section button"), "more sheet");
    const sheetBody = $(choice+" section");
    check(sheetBody.scrollWidth <= sheetBody.clientWidth + 1, "action sheet overflowed horizontally");
    const css = $("style");
    const origCSS = css.textContent;
    css.textContent = origCSS.replaceAll(":active", ":focus-within") + "*{transition:none!important}";
    const opt = $(choice+" section button");
    opt.focus();
    check(getComputedStyle(opt).scale === "none", "full-width sheet option shrank on press");
    css.textContent = origCSS;
    await click(choice+" > header button");
    await until(() => !$(choice), "more sheet closed");

    // 4. Loop chevron aligns with agent chevron in the same repo card.
    const loopCard = $(".loop").closest("[data-list-group]");
    const agentChevron = [...loopCard.querySelectorAll(".agent svg")].at(-1).getBoundingClientRect();
    const loopChevron = loopCard.querySelector(".loopBody .chevron").getBoundingClientRect();
    check(Math.abs(agentChevron.right - loopChevron.right) <= 1, "loop chevron misaligned with agent chevron");

    // 5. Merged page Show more button is centered, not stuck on the left.
    await click("#mergedAll");
    await until(() => $("#mergedMore"), "merged more button");
    const moreRect = $("#mergedMore").getBoundingClientRect();
    const wrapRect = $("#mergedBody").getBoundingClientRect();
    const moreCenter = (moreRect.left + moreRect.right) / 2;
    const wrapCenter = (wrapRect.left + wrapRect.right) / 2;
    check(Math.abs(moreCenter - wrapCenter) <= 2, "Show more button not centered: " + moreCenter + " vs " + wrapCenter);
    await click('#mergedView [aria-label="Back"]');
    await until(() => !$("#mergedView"), "back from merged");

    // 6. Expanded terminal keypad has uniform row and column gaps.
    await click(".agent");
    await until(() => $("#screen"), "terminal");
    await click(".keyboardToggle");
    const keysStyle = getComputedStyle($("#keys"));
    check(keysStyle.rowGap === keysStyle.columnGap && parseFloat(keysStyle.rowGap) >= 5,
      "uneven expanded keypad gaps: " + keysStyle.rowGap + " / " + keysStyle.columnGap);
` + mobileEnd
	testMobilePage(t, stub, check, "--window-size=320,640", "--force-prefers-reduced-motion")
}

// Clean up is in the More menu. Its sheet says what it waits for, as the
// check of all worktrees can take many seconds or fail.
func TestMobileCleanUp(t *testing.T) {
	const stub = mobileStub + `<script>
const old = {repo: "other", name: "old", why: "merged", path: "/old"};
const live = {repo: "other", name: "<b>live</b>", why: "working", path: "/live"};
const checks = [];
const removals = [];
const fetchOther = window.fetch;
window.fetch = (path, opts) => {
  if (path !== "api/gc") {
    return fetchOther(path, opts);
  }
  return new Promise((resolve) => {
    const answer = (body, status = 200) => resolve(new Response(typeof body === "string" ? body : JSON.stringify(body), {status}));
    if (opts.method === "POST") {
      removals.push({paths: JSON.parse(opts.body).paths.join(), answer});
    } else {
      checks.push(answer);
    }
  });
};
</script>`
	const check = mobileHelpers + `
    const text = () => $("#cleanSheet")?.textContent ?? "";
    const open = async () => {
      await click('#home header [aria-label="More"]');
      const item = [...document.querySelectorAll(choice+" section button")].find((b) => b.textContent.startsWith("Clean up"));
      check(item, "no Clean up in the More menu");
      item.click();
      await until(() => !!$("#cleanSheet")?.matches("[data-open]") && !$(choice), "clean up sheet");
    };
    await until(() => $(".agent"), "agents");
    check(!$("#home main").textContent.includes("Clean up"), "Clean up is still in the list");

    // 1. The sheet opens at once, and says that it checks.
    await open();
    await until(() => checks.length === 1, "first check");
    check(text().includes("Checking all worktrees") && !$("#cleanGo"), "no word about the check: " + text());

    // 2. Another clean up runs: say so, and ask again until it is done.
    checks[0]("already cleaning up", 409);
    await until(() => text().includes("Waiting for another clean up"), "word about the other clean up");
    check(!$("#cleanSheet .failure"), "waiting looks like a failure");
    await until(() => checks.length === 2, "second check");

    // 3. A failed check has its reason and Retry.
    checks[1]("gh is down", 500);
    await until(() => $("#cleanSheet .failure")?.textContent.includes("gh is down"), "failed check");
    await click("#cleanSheet .failure button");
    await until(() => checks.length === 3, "check after Retry");
    check(!$("#cleanSheet .failure") && text().includes("Checking all worktrees"), "Retry shows the old failure");

    // 4. The plan shows both lists as text. Close removes nothing.
    checks[2]({remove: [old], keep: [live]});
    await until(() => $("#cleanGo"), "plan");
    check(text().includes("old (other) · merged") && text().includes("<b>live</b> (other) · working"), "wrong plan: " + text());
    check(text().indexOf("Their agents stop") < text().indexOf("Kept"), "reads as if the kept agents stop: " + text());
    check($("#cleanGo").textContent === "Remove 1 worktree", "wrong button: " + $("#cleanGo").textContent);
    await click("#cleanSheet > header > button:first-of-type");
    check(!$("#cleanSheet") && !removals.length, "Close removed worktrees");

    // 5. Two taps remove once, and only what the sheet showed.
    await open();
    await until(() => checks.length === 4, "check of the second sheet");
    checks[3]({remove: [old, {...old, name: "older", path: "/older"}], keep: []});
    await until(() => $("#cleanGo"), "second plan");
    check($("#cleanGo").textContent === "Remove 2 worktrees" && !text().includes("Kept"), "wrong second plan: " + text());
    $("#cleanGo").click();
    $("#cleanGo").click();
    await until(() => $("#cleanGo").disabled && text().includes("Removing 2 worktrees"), "removal under way");
    check(removals.length === 1 && removals[0].paths === "/old,/older", "wrong removal " + JSON.stringify(removals));

    // 6. A removal that fails says why, and checks again.
    removals[0].answer("nothing to remove any more", 409);
    await until(() => document.body.innerText.includes("nothing to remove any more"), "failed removal");
    await until(() => checks.length === 5, "check after a failed removal");
    check(!$("#cleanGo"), "old plan can still be removed");
    checks[4]({remove: [], keep: [live]});
    await until(() => text().includes("Nothing to clean up."), "empty plan");
    check(text().includes("Kept") && !$("#cleanGo"), "wrong empty plan: " + text());
    await click("#cleanSheet > header > button:first-of-type");

    // 7. A removal that works closes the sheet and says so.
    await open();
    await until(() => checks.length === 6, "last check");
    checks[5]({remove: [old], keep: []});
    await click("#cleanGo");
    removals[1].answer({message: "Removing 1 worktree(s)."});
    await until(() => !$("#cleanSheet"), "sheet to close");
    await until(() => document.body.innerText.includes("Removing 1 worktree(s)."), "toast");

    // 8. The reason of a failed removal shows also when another page opened.
    await open();
    await until(() => checks.length === 7, "check before another page");
    checks[6]({remove: [old], keep: []});
    await click("#cleanGo");
    location.hash = "#issues";
    await until(() => $("#issuesView") && !$("#cleanSheet"), "another page");
    removals[2].answer("the disk is full", 500);
    await until(() => document.body.innerText.includes("the disk is full"), "reason on another page");
` + mobileEnd
	testMobilePage(t, stub, check, "--window-size=390,844", "--force-prefers-reduced-motion")
}

func testMobilePage(t *testing.T, stub, check string, flags ...string) {
	t.Helper()
	testBrowserPage(t, "../../phone/index.html", stub, check, flags...)
}

// Headless Chrome draws almost no frames in a test, and a sheet waits for
// frames before it is gone. This gives the page a steady clock.
const frames = `<script>
window.requestAnimationFrame = f => setTimeout(() => f(performance.now()), 16);
window.cancelAnimationFrame = id => clearTimeout(id);
</script>`

func testBrowserPage(t *testing.T, filename, stub, check string, flags ...string) {
	t.Helper()
	if testing.Short() {
		t.Skip("starts Chrome")
	}
	bin := findChrome()
	if bin == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("no Chrome or Chromium on this CI runner")
		}
		t.Skip("no Chrome or Chromium on this machine")
	}
	page, err := os.ReadFile(filename)
	if err != nil {
		t.Fatal(err)
	}
	app := strings.Replace(string(page), "<head>", "<head>"+frames+stub, 1)
	app = strings.Replace(app, "</body>", check+"</body>", 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/analytics.js" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.URL.Path == "/diff.js" {
			http.ServeFile(w, r, "../../phone/diff.js")
			return
		}
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, app)
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	args := []string{"--headless=new", "--disable-gpu", "--no-first-run", "--no-default-browser-check", "--user-data-dir=" + t.TempDir(), "--virtual-time-budget=25000", "--dump-dom"}
	args = append(args, flags...)
	out, err := dumpPage(exec.CommandContext(ctx, bin, append(args, srv.URL+"/")...))
	if err != nil {
		t.Fatalf("chrome: %v", err)
	}
	m := regexp.MustCompile(`(?s)<pre id="mobile-result">(.*?)</pre>`).FindSubmatch(out)
	if m == nil {
		t.Fatal("no mobile test result")
	}
	if got := html.UnescapeString(string(m[1])); got != "ok" {
		t.Error(got)
	}
}

// dumpPage runs Chrome with --dump-dom and gives the page it printed. On a
// busy Mac, Chrome often prints the whole page and then hangs when it closes,
// until its own watchdog stops it. The page is as good then.
func dumpPage(chrome *exec.Cmd) ([]byte, error) {
	// A Chrome helper can keep the output pipes open after Chrome exits.
	// Bound that wait too.
	chrome.WaitDelay = 2 * time.Second
	out, err := chrome.Output()
	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		hung := bytes.Contains(exit.Stderr, []byte("Teardown watchdog expired"))
		if hung && bytes.HasSuffix(bytes.TrimSpace(out), []byte("</html>")) {
			return out, nil
		}
		return out, fmt.Errorf("%w\n%s", err, exit.Stderr)
	}
	if errors.Is(err, exec.ErrWaitDelay) {
		err = nil
	}
	return out, err
}

func TestDumpPage(t *testing.T) {
	const page, half = "<html>ok</html>", "<html>o"
	const hung = "echo 'Teardown watchdog expired; recording dump' >&2; exit 2"
	for name, tc := range map[string]struct{ page, end, want string }{
		"fine":                 {page, "", ""},
		"hung on exit":         {page, hung, ""},
		"hung, half a page":    {half, hung, "exit status 2\nTeardown"},
		"hung, no page":        {"", hung, "exit status 2\nTeardown"},
		"another crash":        {page, "echo crashed >&2; exit 2", "exit status 2\ncrashed"},
		"stopped from outside": {page, "kill -9 $$", "signal: killed"},
	} {
		t.Run(name, func(t *testing.T) {
			out, err := dumpPage(exec.Command("/bin/sh", "-c", `printf '%s\n' "$1"; `+tc.end, "sh", tc.page))
			if got := fmt.Sprint(err); tc.want == "" && err != nil || !strings.HasPrefix(got, tc.want) && tc.want != "" {
				t.Errorf("got %v, want %q", err, tc.want)
			}
			if err == nil && strings.TrimSpace(string(out)) != page {
				t.Errorf("page = %q", out)
			}
		})
	}
}
