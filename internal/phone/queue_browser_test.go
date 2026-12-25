package phone

import "testing"

func TestQueueInThePage(t *testing.T) {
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
