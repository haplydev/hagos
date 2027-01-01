package phone

import "testing"

// appStub is a hub whose agent has an app: POST app starts it, and it is on
// after appReady().
const appStub = mobileStub + `<script>
agent.pane="w1:p1"; agent.status="working"; agent.canOpen=true;
state.agents.push({name:"vm",repo:"other",pane:"w9:p1@vm-1",machine:"vm-1",status:"done"});
let app={state:"off"}, asks=true, opened=[], blocked=false;
const shared="https://mac.tail1.ts.net:8443";
window.open=(url)=>{opened.push(url);return blocked?null:{};};
const hubFetch=window.fetch;
window.fetch=async(path,opts)=>{
  if(!/\/app(\/stop)?$/.test(path))return hubFetch(path,opts);
  if(opts.method!=="POST")return Response.json(app);
  const body=JSON.parse(opts.body);
  mobilePosts.push([path,body]);
  if(asks&&!body.restart)return Response.json({restart:true},{status:409});
  app={state:path.endsWith("/stop")?"stopping":"starting"};
  return Response.json(app);
};
</script>`

func TestOpenAppButton(t *testing.T) {
	t.Parallel()

	testMobilePage(t, appStub, mobileHelpers+`
    const slow=async(fn,what)=>{for(let i=0;i<3&&!fn();i++){try{await until(fn,what)}catch(e){if(i===2)throw e}}};
    const button=()=>$("#aLink #openApp"), link=()=>$('#aLink a[href="'+shared+'"]');
    await until(()=>$(".agent"),"agents");
    location.hash="#a/"+encodeURIComponent(agent.pane);
    await until(button,"the button");
    check(!link(),"a link to an app that is off");
    for(const sel of ["#agentView","#agentView > header","#aLink"]){
      check($(sel).scrollWidth<=$(sel).clientWidth+1,"horizontal overflow "+sel);
    }

    // The agent works, and its dev server would restart: no is no.
    await click("#openApp");
    await until(()=>$(choice),"the question");
    check($(choice).textContent.includes("Restart the dev server?"),"wrong question");
    await click(choice+" > header button");
    await until(()=>button()&&!button().disabled,"the button again");
    check(mobilePosts.length===1&&app.state==="off","started without a yes");

    // With the menu open the question can not show, and a message says so.
    $("#openApp").click();
    $("#more").click();
    await until(()=>document.body.innerText.includes("App not opened: the dev server would restart"),"the message");
    check($(choice+" section").textContent.includes("Destroy"),"the question took the place of the menu");
    await click(choice+" > header button");
    check(mobilePosts.length===2&&app.state==="off","started without a question");

    await click("#openApp");
    await until(()=>$(choice),"the question again");
    await click(choice+" section button");
    await until(()=>$('#aLink button[aria-label="Starting the app"] .spin'),"starting");
    check(mobilePosts.at(-1)[1].restart===true&&!button(),"no restart in the request, or a button while it starts");

    // It fails: the page says why, and Retry starts it again.
    app={state:"off",error:"It did not answer\nThe dev server said:\n  no DATABASE_URL"};
    await slow(()=>$("#agentView .failure")?.textContent.includes("no DATABASE_URL"),"the error");
    check(opened.length===0&&button(),"opened an app that failed");
    asks=false;
    await click("#agentView .failure button");
    await until(()=>$('#aLink button[aria-label="Starting the app"] .spin'),"starting after Retry");
    check(!$("#agentView .failure"),"the old error stays");

    app={state:"on",url:shared};
    await slow(()=>opened.length,"the app to open");
    check(opened.length===1&&opened[0]===shared&&link(),"opened "+JSON.stringify(opened));

    // Stop is in the menu, and Share is not.
    await click("#more");
    check(!$(choice+" section").textContent.includes("Share"),"Share beside the button");
    [...document.querySelectorAll(choice+" section button")].find(b=>b.textContent.includes("Stop the app")).click();
    await until(()=>$('#aLink button[aria-label="Stopping the app"] .spin'),"stopping");
    check(mobilePosts.at(-1)[0].endsWith("/app/stop"),"wrong request "+mobilePosts.at(-1)[0]);
    app={state:"off"};
    await slow(button,"the button after the stop");
    check(opened.length===1,"a stop opened the app");
    await click("#more");
    check(!$(choice+" section").textContent.includes("Stop the app"),"Stop for an app that is off");
    await click(choice+" > header button");

    // Shared, but its server is gone again when the start ends: not "ready",
    // and nothing opens.
    await click("#openApp");
    await until(()=>$('#aLink button[aria-label="Starting the app"] .spin'),"starting once more");
    app={state:"off",url:shared};
    await slow(()=>document.body.innerText.includes("The dev server stopped again"),"the word that it stopped");
    await until(button,"the button after it stopped");
    check(opened.length===1,"opened an app that is off");

    // The browser refuses the window: the link is there, and a word.
    blocked=true;
    await click("#openApp");
    await until(()=>$('#aLink button[aria-label="Starting the app"] .spin'),"starting again");
    app={state:"on",url:shared};
    await slow(link,"the link");
    await until(()=>document.body.innerText.includes("Tap App to open it"),"the word that it is ready");

    // An agent without canOpen (another machine, an older hub) keeps Share.
    location.hash="#a/"+encodeURIComponent("w9:p1@vm-1");
    await until(()=>$("#agentView")?.textContent.includes("vm-1"),"the other agent");
    check(!button()&&!link(),"a button where it does not work");
    await click("#more");
    check($(choice+" section").textContent.includes("Share")&&!$(choice+" section").textContent.includes("Stop the app"),"wrong menu");
`+mobileEnd, "--window-size=390,844", "--force-prefers-reduced-motion")
}
