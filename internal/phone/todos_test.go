package phone

import (
	"net/http"
	"strings"
	"testing"

	"github.com/haplydev/hagos/internal/todo"
)

func TestTodoAPI(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	rm := New(Deps{})
	db, err := todo.DB()
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := todo.Add(db, todo.Step{Text: "make a key"}); err != nil {
		t.Fatal(err)
	}

	// GET /api/state has them; its agents need herdr, so look at the list
	// it uses.
	if list, why := todos(); len(list) != 1 || list[0].Text != "make a key" || why != "" {
		t.Errorf("todos() = %+v, %q", list, why)
	}

	for _, path := range []string{"/api/todos/9/done", "/api/todos/x/done", "/api/todos/0/done"} {
		if rec := draftCall(t, rm, path, `{}`); rec.Code != http.StatusNotFound {
			t.Errorf("%s: %d %s", path, rec.Code, rec.Body)
		}
	}
	for range 2 { // ticked off on the Mac meanwhile: fine
		if rec := draftCall(t, rm, "/api/todos/1/done", `{}`); rec.Code != 200 || !strings.Contains(rec.Body.String(), "hagos todo reopen 1") {
			t.Errorf("done: %d %s", rec.Code, rec.Body)
		}
	}
	if list, _ := todos(); list == nil || len(list) != 0 {
		t.Errorf("after done: %+v", list)
	}
}

func TestStepsInThePage(t *testing.T) {
	const stub = mobileStub + `<script>
const old = new Date(Date.now()-3*3600e3).toISOString();
state.todos = [
  {id:4, text:"Add <img src=x onerror=window.pwned=1> to the secrets", repo:"me/app", name:"eng-1", pr:"https://github.com/me/app/pull/7", before_merge:true, created:old},
  {id:2, text:"Run the workflow at https://example.com/run " + "x".repeat(300), repo:"me/other", path:"/w/x", pr:"javascript:alert(1)", before_merge:false, created:old},
];
const answer = window.fetch;
window.fetch = async (path, opts) => {
  if(path.startsWith("api/todos/")) state.todos = state.todos.filter(s => path !== "api/todos/" + s.id + "/done");
  return answer(path, opts);
};
</script>`
	const check = mobileHelpers + `
    await until(()=>$(".agent"),"agents");
    check(!$("#steps"),"the steps are not only under Needs you");
    check($(".filters .blockedFilter").textContent.includes("3"),"count: "+$(".filters .blockedFilter").textContent);
    await until(()=>document.title.startsWith("(3)"),"the count in the title"); // React sets it after it draws
    await click(".filters .blockedFilter");
    const rows=()=>[...document.querySelectorAll("#steps .step")];
    check(rows().length===2&&$("#steps .sectionTitle span").textContent==="2","rows: "+rows().length);
    check(!window.pwned&&!$("#steps img"),"a step was taken as HTML");
    check(rows()[0].querySelector(".tag").textContent==="Before the merge"&&rows()[1].querySelector(".tag").textContent==="After the merge","what holds the merge");
    check(rows()[0].querySelector("small").textContent==="me/app · eng-1 · 3h ago","facts: "+rows()[0].querySelector("small").textContent);
    check(rows()[0].querySelector("a.link").textContent==="PR #7"&&!rows()[1].querySelector("a.link"),"PR link");
    check(rows()[1].querySelector('a[href="https://example.com/run"]'),"a link in the text");
    check(document.documentElement.scrollWidth<=innerWidth&&rows().every(r=>r.scrollWidth<=r.clientWidth+1),"long step overflowed");

    // No answer to the question ticks nothing off.
    await click('[data-step="4"]');
    check($(choice).textContent.includes("Hagos can merge the PR"),"question: "+$(choice).textContent);
    await click(choice+" > header button");
    await until(()=>!$(choice),"sheet closed");
    check(rows().length===2&&!mobilePosts.length,"ticked off without a yes");
    await click('[data-step="4"]');
    await click(choice+" section button");
    await until(()=>rows().length===1,"step gone");
    check(mobilePosts.length===1&&mobilePosts[0][0]==="api/todos/4/done","posts: "+JSON.stringify(mobilePosts));

    await click('[aria-label="Search agents"]');
    await input(".search input","wont-match");
    check(!$("#steps")&&$("#agents .empty"),"search did not filter the steps");
    await input(".search input","workflow");
    check(rows().length===1&&!$(".agent"),"search did not find the step");

    delete state.todos[0].path;
    for(let i=0;i<100&&$("#steps .tag");i++)await wait(100);
    check(rows().length===1&&!$("#steps .tag"),"still after the merge when the worktree is gone");

    // An older hub sends none.
    delete state.todos;state.todosError="Could not read the steps for you: locked";
    for(let i=0;i<100&&$("#steps");i++)await wait(100);
    check(!$("#steps")&&$("#agents .failure").textContent.includes("locked"),"no reason shown");
` + mobileEnd
	testMobilePage(t, stub, check, "--window-size=320,640", "--force-prefers-reduced-motion")
}
