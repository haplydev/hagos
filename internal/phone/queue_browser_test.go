package phone

import "testing"

func TestQueueInThePage(t *testing.T) {
	t.Parallel()

	const stub = mobileStub + `<script>
const now = Date.now();
const iso = ms => new Date(ms).toISOString();
state.jobs = [
  {id:"j1", text:"Queued from the phone", repo:"other", status:"queued", queue:1, log:"Queued as #1", started:iso(now-60000)},
  {id:"j2", text:"Started after the queue", repo:"other", status:"queued", queue:9, log:"Queued as #9", started:iso(now-30000)},
  {id:"j3", text:"Queued by an older hub", repo:"other", status:"queued", log:"Queued as #8", started:iso(now-30000)},
  {id:"j4", text:"Waits for its turn", repo:"other", status:"waiting", log:"", started:iso(now-30000)},
  {id:"j5", text:"Did not start", repo:"other", status:"failed", log:"no space left", started:iso(now-30000)},
];
state.queue = [
  {id:1, added:iso(now-50000), repo:"other", task:"Queued from the phone", status:"waiting"},
  {id:2, added:iso(now-3600000), repo, on:"vm-1", task:"<img src=x onerror=window.pwned=1>" + " word".repeat(80), status:"waiting", waits:"vm-1 is offline " + "x".repeat(200)},
  {id:3, added:iso(now-120000), repo:"other", task:"loop audit", status:"starting"},
  {id:4, added:iso(now-120000), repo:"other", task:"Broken start", status:"failed", failed:"repo other is not on this machine"},
];
</script>`
	const check = mobileHelpers + `
    await until(()=>$("#queue .queued"),"queue");
    const rows=[...document.querySelectorAll("#queue .queued")];
    check(rows.length===4,"queue rows: "+rows.length);
    check($("#queue .sectionTitle span").textContent==="4","queue count");
    check(!window.pwned&&!$("#queue img"),"task was taken as HTML");
    check(rows[0].querySelector(".tag").textContent==="Waiting","waiting label");
    check(rows[1].textContent.includes("#2 · "+repo+" · on vm-1 · 1h ago"),"meta line: "+rows[1].querySelector("small").textContent);
    check(rows[1].querySelector(".why").textContent.startsWith("Waits: vm-1 is offline"),"why it waits");
    check(rows[2].querySelector(".tag").textContent==="Starting","starting label");
    check(rows[3].querySelector(".tag.danger")&&rows[3].querySelector(".failure").textContent.includes("Could not start: repo other is not on this machine"),"failed item");
    check($(".queueHint").textContent.includes("hagos queue start 4")&&$(".queueHint").textContent.includes("hagos queue rm 4"),"hint for failed item");
    check(document.documentElement.scrollWidth<=innerWidth&&rows.every(r=>r.scrollWidth<=r.clientWidth+1),"long queue text overflowed");
    const jobs=[...document.querySelectorAll("#jobs .job")].map(j=>j.textContent);
    check(!jobs.some(t=>t.includes("Queued from the phone")),"queued start shown twice");
    check(!jobs.some(t=>t.includes("Started after the queue")),"start came back as Queued after it left the queue");
    check(jobs.some(t=>t.includes("Queued by an older hub")),"start without a queue number hidden");
    const tags=[...document.querySelectorAll("#jobs .job .tag")].map(t=>t.textContent).join();
    check(tags==="Queued,Waiting,Failed","labels of the starts: "+tags);

    // A queue that could not be read says so; an empty one shows nothing.
    state.queue=[];state.queueError="Could not read the queue: database is locked";
    const poll=async(fn,what)=>{ for(let i=0;i<100&&!fn();i++)await wait(100); check(fn(),"no "+what+" after the next poll"); };
    await poll(()=>!$("#queue .queued")&&$("#queue .failure"),"queue error");
    check($("#queue .failure").textContent.includes("database is locked"),"queue error text");
    check($("#jobs").textContent.includes("Queued from the phone"),"queued start hidden while the queue cannot be read");
    delete state.queue;delete state.queueError;
    await poll(()=>!$("#queue"),"empty queue section for an older hub");
    check($(".agent"),"dashboard broke without a queue");
` + mobileEnd
	testMobilePage(t, stub, check, "--window-size=320,640", "--force-prefers-reduced-motion")
}

func TestManageQueueInThePage(t *testing.T) {
	t.Parallel()

	const stub = mobileStub + `<script>
state.manageQueue = true;
const added = new Date().toISOString();
state.queue = [
  {id:1, added, repo:"app", task:"loop audit", status:"waiting", version:"loop", loop:true},
  {id:4, added, repo:"app", task:"Started", status:"starting", version:"start"},
  {id:8, added, repo:"app", task:"Broken", status:"failed", version:"failed"},
  {id:12, added, repo:"app", task:"Check login", status:"waiting", version:"first", editable:true},
];
let failEdit = true;
const previous = window.fetch;
window.fetch = async (path, opts) => {
  if (!path.startsWith("api/queue/")) return previous(path, opts);
  const body = JSON.parse(opts.body);
  mobilePosts.push([path,body]);
  if (path==="api/queue/12/front") {
    state.queue.unshift(state.queue.pop());
    state.queue[0].version = "moved";
  } else if (path==="api/queue/12/edit") {
    if (failEdit) {
      failEdit = false;
      return new Response("Cannot save the queue",{status:409});
    }
    state.queue[0].task = body.text;
  } else if (path==="api/queue/8/remove") {
    state.queue = state.queue.filter(q=>q.id!==8);
  } else return new Response("Unexpected change",{status:400});
  return new Response(JSON.stringify({message:"Saved"}));
};
</script>`
	const check = mobileHelpers + `
    const open = async id => {
      await click('[data-queue="'+id+'"] button');
      await until(()=>$(choice+" section button"),"queue menu");
    };
    const pick = async label => {
      const find = () => [...document.querySelectorAll(choice+" section button")].find(b=>b.textContent.startsWith(label));
      await until(find,label);
      find().click();
      await wait(60);
    };
    await open(12);
    check(!$('[data-queue="4"] button'),"a starting task has controls");
    check(!$(choice).textContent.includes("Move down"),"last task can move down");
    await pick("Move to front");
    await until(()=>$(".queued").dataset.queue==="12","updated order");
    check(mobilePosts[0][1].version==="first","no version on move");

    await open(12);
    check($(choice).textContent.includes("Move down")&&!$(choice).textContent.includes("Move to front"),"first item choices");
    await pick("Edit prompt");
    await until(()=>$("#queuePrompt"),"edit sheet");
    check($("#queuePrompt").value==="Check login","wrong prompt");
    const text = "Check login\nAlso try <img src=x>";
    await input("#queuePrompt",text);
    $("#queueEdit form").requestSubmit();
    $("#queueEdit form").requestSubmit();
    await until(()=>$("#queueEdit .failure"),"edit error");
    check(mobilePosts.length===2&&$("#queuePrompt").value===text,"lost edit or sent twice");
    await click('#queueEdit [type="submit"]');
    await until(()=>!$("#queueEdit")&&$(".queued").textContent.includes(text),"updated prompt");
    check(mobilePosts[2][1].version==="moved"&&!$("#queue img"),"stale version or unescaped prompt");

    await open(1);
    check(!$(choice).textContent.includes("Edit prompt"),"edit on a loop");
    await pick("Remove from queue");
    await until(()=>$(choice)?.textContent.includes("pending runs"),"loop skip warning");
    await click(choice+" header button");
    check(mobilePosts.length===3,"removed despite cancel");

    await open(8);
    check(!$(choice).textContent.includes("Move"),"failed task can move");
    await pick("Remove from queue");
    await until(()=>$(choice)?.textContent.includes("Remove #8"),"confirm removal");
    await pick("Remove");
    await until(()=>!$('[data-queue="8"]'),"removed task");
    check(mobilePosts.length===4&&mobilePosts[3][1].version==="failed","wrong removal");
` + mobileEnd
	testMobilePage(t, stub, check, "--window-size=390,844", "--force-prefers-reduced-motion")
}
