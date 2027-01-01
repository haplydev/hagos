package phone

import "testing"

func TestNeedsYouStalledMerge(t *testing.T) {
	t.Parallel()

	testMobilePage(t, mobileStub+`<script>
const stalled={...agent, name:"behind", status:"idle", machine:"mac", prNumber:319,
  mergeWait:{since:new Date(Date.now()-22*60000).toISOString(),
    reason:"The PR has new commits",next:"Pull them into the worktree."}};
state.agents=[stalled, {...agent, name:"quiet", pane:"w2", status:"done", prNumber:18}];
</script>`, mobileHelpers+`
    await until(()=>$(".agent"),"agents");
    await click(".filters .blockedFilter");
    check($(".filters .blockedFilter span + span").textContent==="1","idle merge missing from Needs you");
    await until(()=>document.title==="(1) Hagos","the count in the title"); // React sets it after it draws
    check(document.querySelectorAll(".agent").length===1&&$(".status.idle"),"wrong agents or lost real status");
    check($(".repoName").textContent===repo&&!$(".group.quiet")&&$(".counts .blocked"),"repo still quiet");
    const text=$("#agents").textContent;
    for(const part of ["mac","#319","22m","The PR has new commits","Pull them into the worktree."]){
      check(text.includes(part),"missing "+part+" in "+text);
    }
    for(const sel of ["#home",".wrap","#agents [data-list-group]",".mergeWait"]){
      check($(sel).scrollWidth<=$(sel).clientWidth+1,"horizontal overflow "+sel);
    }
    check($(".agent").hash==="#a/w1%3Ap1%40mac","wrong agent link");
    check($(".agent").matches("[data-marker]"),"no mark on an agent that needs you for its merge");
    await click('#agents a[href="#a/w1%3Ap1%40mac/pr"]');
    await until(()=>$("#prText")?.textContent==="Hello","PR");
    check(!$("#agentView"),"PR opened from dashboard inserted a terminal behind it");
    await click('#prView [aria-label="Back"]');
    await until(()=>!$("#prView")&&!location.hash,"back from PR to dashboard");
    stalled.status="blocked";
    window.dispatchEvent(new Event("online"));
    await until(()=>$(".status.blocked"),"blocked agent");
    check($(".filters .blockedFilter span + span").textContent==="1","counted the same agent twice");
    delete stalled.mergeWait;
    stalled.status="working";
    window.dispatchEvent(new Event("online"));
    await until(()=>$("#agents").textContent.includes("All caught up"),"wait to clear");
    check($(".filters .blockedFilter span + span").textContent==="0","stale count");
    await until(()=>document.title==="Hagos","no count in the title");
`+mobileEnd, "--window-size=320,640", "--force-prefers-reduced-motion")
}
