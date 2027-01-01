package phone

import "testing"

func TestMergeButton(t *testing.T) {
	t.Parallel()

	testMobilePage(t, mobileStub+`<script>
agent.status="idle"; agent.machine="mac";
const head="a".repeat(40), looks=[];
let merge={number:52, state:"open", head, base:"main", method:"squash", blocks:[
  {reason:"The agent is still working."},
  {reason:"1 check failed: <img src=x>"+"long-name-".repeat(30)+".", next:"Check the failures and ask the agent to fix them."}]};
let mergeError, mergeRefuse="Not merged. The agent is still working.";
const stubFetch=window.fetch;
window.fetch=async(path,opts)=>{
  if(!path.endsWith("/merge"))return stubFetch(path,opts);
  if(opts.method==="POST"){
    mobilePosts.push([path,JSON.parse(opts.body)]);
    if(mergeRefuse)return new Response(mergeRefuse,{status:409});
    merge={...merge,state:"merged"};
    return new Response(JSON.stringify({merged:true,message:"Merged PR #52."}));
  }
  looks.push(path);
  if(mergeError)return new Response(mergeError,{status:404});
  return new Response(JSON.stringify(merge));
};
location.hash="#a/"+encodeURIComponent(agent.pane)+"/pr";
</script>`, mobileHelpers+`
    const again=async(what,fn)=>{
      const n=looks.length;
      window.dispatchEvent(new Event("online"));
      await until(()=>looks.length>n,"another look");
      await until(fn,what);
    };
    const posts=()=>mobilePosts.filter(([p])=>p.endsWith("/merge"));

    await until(()=>$("#mergeWhy li"),"the reasons");
    check($("#merge").disabled&&$("#merge").textContent==="Squash and merge","the button is on, or has the wrong text");
    check($("#merge").getAttribute("aria-describedby")==="mergeWhy","the button does not say why it is off");
    const why=$(".mergeBox").textContent;
    for(const part of ["Not ready to merge","The agent is still working.","<img src=x>","ask the agent to fix them"]){
      check(why.includes(part),"missing "+part+" in "+why);
    }
    check(!$(".mergeBox img"),"a check's name became HTML");
    for(const sel of ["#prBody",".mergeBox"]){
      check($(sel).scrollWidth<=$(sel).clientWidth+1,"horizontal overflow "+sel);
    }

    merge={...merge,blocks:[],notes:["The last review found 2 findings."]};
    await again("ready",()=>!$("#merge").disabled);
    check($(".mergeBox").textContent.includes("Ready to merge")&&$(".mergeNote").textContent.includes("2 findings"),"ready, but no note");

    mergeError="404 page not found";
    await again("old machine",()=>$(".mergeBox .failure"));
    check($("#merge").disabled&&$(".mergeBox .failure").textContent.includes("Update Hagos on mac"),"an old answer keeps the button on");
    mergeError=undefined;
    await again("ready again",()=>!$("#merge").disabled);

    await click("#merge");
    await until(()=>$(choice+" section button"),"the question");
    check(!posts().length,"merged without asking");
    check($(choice).textContent.includes("#52")&&$(choice).textContent.includes("main")&&$(choice).textContent.includes("2 findings"),"the question does not say what merges");
    await click(choice+" section button");
    await until(()=>document.body.innerText.includes(mergeRefuse),"why it was refused");
    check(posts().length===1&&posts()[0][1].head===head,"wrong request "+JSON.stringify(posts()));

    mergeRefuse="";
    await until(()=>!$(choice+" section button")&&!$("#merge").disabled,"ready after a refusal");
    await click("#merge");
    await until(()=>$(choice+" section button"),"the question again");
    await click(choice+" section button");
    await until(()=>!$(".mergeBox"),"the merge box to go");
    check(posts().length===2&&document.body.innerText.includes("Merged PR #52."),"no word that it merged");
`+mobileEnd, "--window-size=320,640", "--force-prefers-reduced-motion")
}

func TestApproveButton(t *testing.T) {
	t.Parallel()

	testMobilePage(t, mobileStub+`<script>
const head="0123456789".repeat(4), posts=[];
const offer={number:52,head,repo:"team/app",login:"hagos-bot",base:"main"};
const pr={number:52,head,url:"https://github.com/team/app/pull/52",title:"New calendar",status:"waiting",html:""};
const merge={number:52,head,state:"open",base:"main",method:"squash",blocks:[
  {reason:"Checks are still running."},
  {reason:"The PR needs an approving review.",next:"Ask someone to review it on GitHub."}]};
const stubFetch=window.fetch;
let available=null, reads=0, release;
window.fetch=async(path,opts)=>{
  const answer=body=>new Response(JSON.stringify(body));
  if(path.endsWith("/pr"))return answer(pr);
  if(path.endsWith("/merge"))return answer(merge);
  if(!path.endsWith("/approve"))return stubFetch(path,opts);
  if(opts.method==="GET"){
    reads++;
    return answer(available);
  }
  posts.push([path, JSON.parse(opts.body)]);
  if(posts.length===1)return new Response("Review it again before approving.",{status:409});
  await new Promise(r=>release=r);
  available=null;
  pr.status="approved";
  merge.blocks=[];
  return answer({message:"Approved #52 as hagos-bot."});
};
location.hash="#a/"+encodeURIComponent(agent.pane)+"/pr";
</script>`, mobileHelpers+`
    await until(()=>$("#mergeWhy small"),"an older machine");
    check(!reads && !$("#approve"),"offered approval on an older machine");
    merge.blocks[1].needsReview=true;
    window.dispatchEvent(new Event("online"));
    await until(()=>reads && $("#mergeWhy li"),"the review requirement");
    check(!$("#approve") && $("#mergeWhy small").textContent.includes("GitHub"),"no bot configured");
    available={...offer,head:"b".repeat(40)};
    window.dispatchEvent(new Event("online"));
    await until(()=>reads>=2,"a new commit");
    await wait(50);
    check(!$("#approve"),"offered the wrong commit");

    available=offer;
    window.dispatchEvent(new Event("online"));
    await until(()=>$("#approve"),"approval button");
    check($("#merge").disabled && !$("#approve").disabled && !$("#mergeWhy small"),"approval with checks pending");
    await click("#approve");
    await until(()=>$(choice+" section button"),"confirmation");
    for(const text of ["team/app#52","@hagos-bot",head.slice(0,7),"main","auto-merge"]){
      check($(choice).textContent.includes(text),"confirmation missing "+text);
    }
    await click(choice+" > header button");
    await until(()=>!$(choice)&&!$("#approve").disabled,"cancel");
    check(!posts.length,"approved without confirming");

    await click("#approve");
    await click(choice+" section button");
    await until(()=>document.body.innerText.includes("Review it again"),"error about the new commit");
    check(posts.length===1 && posts[0][0]==="api/agents/w1%3Ap1%40mac/approve" &&
      JSON.stringify(posts[0][1])===JSON.stringify(offer),"wrong request "+JSON.stringify(posts));
    await until(()=>!$(choice)&&$("#approve")&&!$("#approve").disabled,"ready after refusal");

    $("#approve").click();$("#approve").click();
    await click(choice+" section button");
    await until(()=>release && $("#approve").disabled,"busy");
    check(posts.length===2,"approved twice");
    release();
    await until(()=>!$("#approve")&&!$("#merge").disabled,"ready to merge after approval");
    check(document.body.innerText.includes("Approved #52 as hagos-bot.")&&!mobilePosts.length,"missing success or also merged");
`+mobileEnd, "--window-size=390,844", "--force-prefers-reduced-motion")
}
