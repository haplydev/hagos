import "@devmoods/ui/global.css";
import "@devmoods/ui/styles.css";
import "./style.css";
import "./markdown.css";
import {
  createTheme,
  convertToDarkTheme,
  LocaleProvider,
  PullToRefresh,
  Skeleton,
  ThemeProvider,
  ToastProvider,
  useMedia,
} from "@devmoods/ui";
import { useEffect, useLayoutEffect, useRef, useState } from "react";
import { createRoot } from "react-dom/client";
import {
  LuChevronsUpDown,
  LuEllipsis,
  LuFileText,
  LuMonitor,
  LuMoon,
  LuPenLine,
  LuRefreshCw,
  LuSun,
} from "react-icons/lu";
import { api, readState, usePoll, type RequestError } from "./api";
import { hello, switchHub, useHubName, useVisible, useViewport } from "./platform";
import { store, type Hub, type Repeat, type Start } from "./model";
import { ActionsProvider, Failure, HubContext, useUI, type Option } from "./ui";
import { follow, navigate, route, useHash } from "./navigation";
import { Composer } from "./composer";
import { Agents } from "./agents";
import { Jobs, LoopSheet } from "./loops";
import { Terminal } from "./terminal";
import { Reader } from "./reader";
import { ArchivePage, IssueList, Overview, Recent, useArchive } from "./github";
import { Bell } from "./notifications";

const light = createTheme({
  fonts: { base: '-apple-system,BlinkMacSystemFont,"Segoe UI",sans-serif' },
  colors: { primary: "#273349", secondary: "#de9000" },
  borderRadius: { m: "14px", s: "10px" },
});
const dark = convertToDarkTheme(light);
const themes = ["", "light", "dark"];
function Root() {
  const [theme, setTheme] = useState(() => store.get("theme"));
  const systemDark = useMedia("(prefers-color-scheme: dark)");
  const night = theme ? theme === "dark" : systemDark;
  useLayoutEffect(() => {
    const root = document.documentElement;
    root.dataset.theme = theme;
    store.set("theme", theme);
    for (const meta of document.querySelectorAll<HTMLMetaElement>('meta[name="theme-color"]'))
      meta.content = night ? "#101216" : "#f4f5f7";
  }, [theme, night]);
  return (
    <LocaleProvider locale="en-GB">
      <ThemeProvider theme={night ? dark : light}>
        <ToastProvider>
          <ActionsProvider>
            <App
              theme={theme}
              cycle={() => setTheme(themes[(themes.indexOf(theme) + 1) % themes.length])}
            />
          </ActionsProvider>
        </ToastProvider>
      </ThemeProvider>
    </LocaleProvider>
  );
}

function Conn({ error }: { error?: RequestError }) {
  return (
    <span id="conn" role="status" className={error ? "show" : ""} title={error?.message}>
      {error
        ? error.offline
          ? "Offline"
          : /forbidden|only /i.test(error.message)
            ? "No access"
            : "Error"
        : ""}
    </span>
  );
}
const empty: Hub = {
  agents: [],
  jobs: [],
  loops: [],
  loopTemplates: [],
  drafts: [],
  pages: [],
  repos: [],
  repoDirs: [],
  machines: [],
  choices: {},
  kinds: [],
  harness: "",
  gh: false,
};
function App({ theme, cycle }: { theme: string; cycle: () => void }) {
  const visible = useVisible();
  const hub = useHubName();
  useViewport();
  // Let the app uncover the page as soon as the dashboard has mounted.
  useLayoutEffect(() => {
    void hello();
  }, []);
  const { choose, fail } = useUI();
  const hash = useHash();
  const { pane, repo, pr, merged, repeat } = route(hash);
  const home = !pane && repo === undefined && !merged;
  const [start, setStart] = useState<Start>();
  const [loop, setLoop] = useState<Repeat>();
  const [scrolled, setScrolled] = useState(false);
  const main = useRef<HTMLDivElement>(null);
  const state = usePoll(visible, readState, (s, err) =>
    err ? 5000 : s?.jobs.some((j) => ["running", "waiting"].includes(j.status)) ? 1500 : 4000,
  );
  const data = state.data || empty;
  const archive = useArchive(visible);
  const waiting = data.agents.filter((a) => a.status === "blocked").length;
  useEffect(() => {
    document.title = waiting ? "(" + waiting + ") Hagos" : "Hagos";
  }, [waiting]);
  useEffect(() => {
    setStart(undefined);
    setLoop(undefined);
    if (repeat) {
      navigate("", true);
      void api<Repeat>("api/loops/repeat/" + encodeURIComponent(repeat)).then((r) => {
        if (!location.hash) setLoop(r);
      }, fail);
    }
  }, [hash]);
  useEffect(() => {
    if (merged && archive.list.length) void archive.refresh();
  }, [merged]);
  const got = !!state.data;
  useEffect(() => {
    const task = document.getElementById("new");
    if (!task) return;
    const observer = new IntersectionObserver(([entry]) => setScrolled(!entry.isIntersecting));
    observer.observe(task);
    return () => observer.disconnect();
  }, [got]);
  function compose() {
    main.current?.scrollTo(0, 0);
    document.getElementById("task")?.focus();
  }
  async function refresh() {
    await Promise.all([state.refresh(), archive.refresh()]);
  }
  async function more() {
    const pages = data.pages.filter((p) => {
      try {
        const url = new URL(p.href, location.href);
        return url.origin === location.origin && /^\/(api\/plugins|p)\/[^/]+\//.test(url.pathname);
      } catch {
        return false;
      }
    });
    const next = themes[(themes.indexOf(theme) + 1) % themes.length];
    const options = pages.map<Option>((p) => [p.title, false, p.plugin + " plugin", <LuFileText />]);
    const i = await choose("More", "Hagos Web " + document.documentElement.dataset.version, [
      ...options,
      ["Reload the app", false, "Loads this hub's page again", <LuRefreshCw />],
      [
        next ? "Use the " + next + " theme" : "Follow the system theme",
        false,
        "Theme: " + (theme || "auto"),
        next === "light" ? <LuSun /> : next ? <LuMoon /> : <LuMonitor />,
      ],
    ]);
    if (i < 0) return;
    if (i < pages.length) location.href = pages[i].href;
    else if (i === pages.length) location.reload();
    else cycle();
  }
  const agent = data.agents.find((a) => a.pane === pane);
  return (
    <HubContext value={{ state: data, refresh: state.refresh, start: setStart, newLoop: setLoop }}>
      <div onClick={follow}>
        <div id="home" inert={!home} ref={main}>
          <header>
            <div className="brand">
              <img alt="" src="icon-180.png" />
              Hagos
            </div>
            {!hub && <Conn error={state.error} />}
            <Bell />
            <button
              id="theme"
              className="icon"
              aria-label={"Theme: " + (theme || "auto")}
              onClick={cycle}
            >
              {theme === "light" ? <LuSun /> : theme ? <LuMoon /> : <LuMonitor />}
            </button>
            <button className="icon" aria-label="More" onClick={more}>
              <LuEllipsis />
            </button>
          </header>
          <PullToRefresh as="main" disabled={!home} onRefresh={refresh}>
            <div className="wrap">
              {state.error && <Failure text={state.error.message} retry={refresh} />}
              {!got ? (
                !state.error && (
                  <div className="loading">
                    <Skeleton height={145} />
                    <Skeleton width="40%" height={30} />
                    <Skeleton height={230} />
                  </div>
                )
              ) : (
                <>
                  <Composer />
                  <Jobs />
                  <Agents />
                  <Recent archive={archive} />
                </>
              )}
            </div>
          </PullToRefresh>
          <nav id="dock" hidden={!hub} aria-label="Hub">
            {hub && <Conn error={state.error} />}
            <button id="hubs" hidden={!hub} aria-label={"Switch hub, now " + hub} onClick={switchHub}>
              <span id="hubName">{hub}</span>
              <LuChevronsUpDown />
            </button>
            <button id="dockMore" className="icon" aria-label="More" onClick={more}>
              <LuEllipsis />
            </button>
          </nav>
          {scrolled && (
            <button className="composeShortcut" aria-label="New work" onClick={compose}>
              <LuPenLine />
            </button>
          )}
        </div>
        {repo === "" && <Overview agents={data.agents} />}
        {repo && (
          <IssueList
            key={"issues:" + repo}
            repo={repo}
            agents={data.agents}
            jobs={data.jobs}
            start={setStart}
          />
        )}
        {merged && <ArchivePage archive={archive} />}
        {pane && (
          <Terminal
            key={"terminal:" + pane}
            pane={pane}
            agent={agent}
            under={!!pr}
            gone={got && !agent && !state.error}
            refresh={state.refresh}
          />
        )}
        {pane && pr && <Reader key={"pr:" + pane} pane={pane} />}
        {start && (
          <Composer key={"start:" + start.repo} start={start} close={() => setStart(undefined)} />
        )}
        {loop && <LoopSheet repeat={loop} close={() => setLoop(undefined)} />}
      </div>
    </HubContext>
  );
}

createRoot(document.getElementById("root")!).render(<Root />);
