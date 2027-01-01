package phone

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

// TestSiteShots checks that the site has each picture of the phone app it
// shows, in all themes, and no picture that nothing shows.
func TestSiteShots(t *testing.T) {
	site, err := os.ReadFile("../../site/index.html")
	if err != nil {
		t.Fatal(err)
	}

	shown := map[string]bool{}
	for _, m := range regexp.MustCompile(`src="shots/([^"]+)"`).FindAllSubmatch(site, -1) {
		shown[string(m[1])] = true
	}
	for _, m := range regexp.MustCompile(`data-shot="([^"]+)"`).FindAllSubmatch(site, -1) {
		for _, theme := range []string{"light", "dark", "eink"} {
			shown[string(m[1])+"-"+theme+".webp"] = true
		}
	}
	if len(shown) == 0 {
		t.Fatal("site/index.html shows no pictures from site/shots")
	}

	files, err := filepath.Glob("../../site/shots/*")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		name := filepath.Base(f)
		if !shown[name] {
			t.Errorf("site/index.html does not show site/shots/%s: remove it, also from assets/phone-shots/screens.mjs", name)
		}
		delete(shown, name)
	}
	for name := range shown {
		t.Errorf("site/index.html shows shots/%s, which is not in site/shots. Add it to assets/phone-shots/screens.mjs and run make phone-shots.", name)
	}
}

// The page server in testBrowserPage serves no media. Stand in for the
// decoder so we can also try a browser that can't play the film.
func TestSiteVideo(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"tour.mp4", "tour.webp"} {
		info, err := os.Stat("../../site/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if !info.Mode().IsRegular() || info.Size() == 0 {
			t.Fatalf("no media in site/%s", name)
		}
	}

	testBrowserPage(t, "../../site/index.html", "", mobileHelpers+`
    const link = $("#demo"), player = $("#tourPlayer"), video = $("#tourPlayer video");
    check(!player.open && video.controls && video.playsInline, "missing inline player with controls");
    check(!video.autoplay && video.preload === "none", "video starts or loads on page view");
    check(video.src.endsWith("/tour.mp4") && link.href === video.src, "no direct link without JS");
    check(video.poster.endsWith("/tour.webp") && $("#demo img").src === video.poster, "wrong poster");

    let playing = false;
    video.play = async () => { playing = true; };
    video.pause = () => { playing = false; };
    link.focus();
    await click("#demo");
    check(player.open && playing, "watch didn't start playback");
    video.dispatchEvent(new Event("playing"));
    check($("#filmError").hidden, "playback didn't clear the error");
    await click("#tourPlayer button");
    check(!player.open && document.activeElement === link, "didn't return to the poster");

    // Chrome queues the native close event for its next frame. Virtual
    // time can finish without that frame, so deliver the event here.
    player.dispatchEvent(new Event("close"));
    check(!playing, "didn't pause on close");

    video.play = async () => { throw new DOMException("codec", "NotSupportedError"); };
    await click("#demo");
    check(player.open && !$("#filmError").hidden, "no playback error");
    check($("#tourPlayer [download]").href === video.src, "missing download");
    await click("#tourPlayer summary");
    const transcript = $("#tourPlayer details");
    check(transcript.open, "transcript didn't open");
    for (const step of ["orbit-api", "orbit-web", "Herdr", "Ship it", "hagos ship", "PR #128", "Oslo"]) {
      check(transcript.textContent.includes(step), "missing from transcript: " + step);
    }
  `+mobileEnd, "--window-size=500,844", "--force-prefers-reduced-motion")
}

// TestSitePhoneDemo switches the theme of the phone pictures.
func TestSitePhoneDemo(t *testing.T) {
	t.Parallel()

	testBrowserPage(t, "../../site/index.html", "", mobileHelpers+`
    const shots = Array.from(document.querySelectorAll("#phone [data-shot]"));
    const all = theme => shots.every(img => img.getAttribute("src") === "shots/" + img.dataset.shot + "-" + theme + ".webp");
    check(shots.length > 0 && all("light"), "the phone does not start in light");

    for (const theme of ["dark", "eink", "light"]) {
      await click("#" + theme);
      check(all(theme), "wrong pictures for " + theme);
      check($("#heroPhone img").getAttribute("src") === "shots/before-light.webp", theme + " leaked to the hero phone");
    }

    const screens = document.querySelectorAll(".phone .scr").length;
    check(document.querySelectorAll(".phone .status").length === screens, "a phone has no status bar, or two");
  `+mobileEnd, "--window-size=1200,900", "--force-prefers-reduced-motion")
}

// TestSiteFooter checks that no footer link breaks in two lines on a phone.
// Headless Chrome windows are not that narrow, so the page is.
func TestSiteFooter(t *testing.T) {
	t.Parallel()

	testBrowserPage(t, "../../site/index.html", "", mobileHelpers+`
    document.body.style.width = "320px";
    const links = Array.from(document.querySelectorAll("footer .r a"));
    check(links.length > 0, "no links in the footer");

    for (const link of links) {
      check(link.getClientRects().length === 1 && link.offsetHeight < 30, "breaks in two lines: " + link.textContent);
      check(link.getBoundingClientRect().right <= 320, "outside the page: " + link.textContent);
    }
  `+mobileEnd, "--window-size=500,844", "--force-prefers-reduced-motion")
}

// TestSiteWorkflows picks each workflow and goes through its steps.
func TestSiteWorkflows(t *testing.T) {
	t.Parallel()

	testBrowserPage(t, "../../site/index.html", "", mobileHelpers+`
    const tabs = Array.from(document.querySelectorAll(".flow-tabs button"));
    const flows = Array.from(document.querySelectorAll(".flow"));
    const visible = el => el.getBoundingClientRect().height > 0;
    check(tabs.length > 1 && tabs.length === flows.length, "not one tab per workflow");

    for (const [i, tab] of tabs.entries()) {
      tab.click();
      check(flows.filter(visible).length === 1 && visible(flows[i]), "wrong workflow for tab " + i);
      check(tabs.filter(t => t.getAttribute("aria-pressed") === "true").length === 1 && tab.getAttribute("aria-pressed") === "true", "wrong tab is on: " + i);

      const steps = Array.from(flows[i].children);
      check(steps[0].matches(".on"), "workflow " + i + " does not start at its first step");
      check(flows[i].querySelectorAll(".rail").length === steps.length - 1, "missing lines in workflow " + i);

      for (const [k, step] of steps.entries()) {
        const button = step.querySelector("button");
        button.click();
        const open = steps.filter(s => visible(s.querySelector(".view")));
        check(open.length === 1 && open[0] === step, "wrong picture for step " + k + " of workflow " + i);
        check(steps.filter(s => s.querySelector("button").getAttribute("aria-expanded") === "true").length === 1 && button.getAttribute("aria-expanded") === "true", "wrong step is open: " + k);
      }
    }
  `+mobileEnd, "--window-size=1200,900", "--force-prefers-reduced-motion")
}

// On a narrow window the picture opens under its step, so the step you tap
// must not move when the one above it closes.
func TestSiteWorkflowsNarrow(t *testing.T) {
	t.Parallel()

	testBrowserPage(t, "../../site/index.html", "", mobileHelpers+`
    const steps = Array.from(document.querySelectorAll("#flow-bug > li"));
    check(steps[0].querySelector(".view").getBoundingClientRect().top >= steps[0].querySelector("button").getBoundingClientRect().bottom, "the picture is not under its step");

    const step = steps[3], button = step.querySelector("button");
    button.scrollIntoView({ block: "center", behavior: "instant" });
    const before = button.getBoundingClientRect().top;
    button.click();
    await new Promise(done => setTimeout(done, 200));
    const after = button.getBoundingClientRect().top;
    check(step.matches(".on") && Math.abs(after - before) < 2, "the step moved from " + before + " to " + after);
  `+mobileEnd, "--window-size=500,900", "--force-prefers-reduced-motion")
}
