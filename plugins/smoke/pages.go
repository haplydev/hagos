package main

import (
	"bytes"
	"html/template"
	"os"
	"path/filepath"
	"slices"
)

// The phone app shows pages/ of the plugin's state folder: index.html
// lists the checks, and each check has a folder with its page and
// screenshots. What the app printed is other people's text, so it all goes
// through html/template.

func pagesDir() string { return filepath.Join(stateDir(), "pages") }

func mkdir(dir string) error { return os.MkdirAll(dir, 0o700) }

// removePages removes the folders of checks that are gone.
func removePages(ids []string) {
	for _, id := range ids {
		if checkIDRe.MatchString(id) {
			os.RemoveAll(filepath.Join(pagesDir(), id))
		}
	}
}

const style = `<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<style>
:root { color-scheme: light dark; --bg: #fff; --fg: #1f2328; --faint: #656d76; --line: #d0d7de; --accent: #0969da; --bad: #cf222e; --good: #1a7f37; --code: #eff1f3; }
@media (prefers-color-scheme: dark) { :root { --bg: #0d1117; --fg: #e6edf3; --faint: #8d96a0; --line: #30363d; --accent: #4493f8; --bad: #f85149; --good: #3fb950; --code: #262c36; } }
body { margin: 0; background: var(--bg); color: var(--fg); font: 16px/1.5 -apple-system, system-ui, sans-serif; }
main { max-width: 760px; margin: 0 auto; padding: 16px 16px 48px; }
a { color: var(--accent); }
.faint { color: var(--faint); font-size: 14px; }
.broken, .error { color: var(--bad); } .ok { color: var(--good); }
ul { padding-left: 20px; } li { margin: 6px 0; }
pre { background: var(--code); padding: 8px; overflow-x: auto; font-size: 13px; white-space: pre-wrap; word-break: break-word; }
img { max-width: 100%; border: 1px solid var(--line); }
section { border-top: 1px solid var(--line); margin-top: 16px; }
</style>`

var listPage = template.Must(template.New("list").Parse(`<!doctype html>
<html lang="en"><head>` + style + `
<title>Smoke</title></head><body><main>
<p class="faint"><a href="../../../">Hagos</a></p>
<h1>Smoke checks</h1>
{{if not .}}<p>No checks yet. They come after a deploy (<a href="https://github.com/haplydev/hagos/blob/main/docs/deploys.md">docs/deploys.md</a>).</p>{{end}}
<ul>{{range .}}
<li><a href="{{.ID}}/">{{.Repo}}</a> <span class="{{.Class}}">{{.State}}</span> <span class="faint">{{.When}} · {{.Commit}} · {{.Env}}</span>{{if .What}}<br>{{.What}}{{end}}</li>{{end}}
</ul>
</main></body></html>
`))

var checkPage = template.Must(template.New("check").Parse(`<!doctype html>
<html lang="en"><head>` + style + `
<title>Smoke {{.C.ID}}</title></head><body><main>
<p class="faint"><a href="../">Smoke checks</a></p>
<h1>{{.C.Repo}} <span class="{{.Class}}">{{.C.State}}</span></h1>
<p class="faint">Deploy of {{.C.Commit}} to {{.C.Env}}{{if .C.App}} ({{.C.App}}){{end}} at {{.Deployed}}{{if .C.Rollback}}, a rollback{{end}}. Checked {{.Checked}}, try {{.C.Tries}}.</p>
{{if .C.Problem}}<p class="error">{{.C.Problem}}</p>{{end}}
{{if .C.Agent}}<p>An agent works on it.</p>{{else if .C.Waits}}<p>The agent from <a href="../{{.C.Waits}}/">{{.C.Waits}}</a> works on it.</p>{{end}}
{{if .C.PRs}}<h2>Went live</h2><ul>{{range .C.PRs}}<li>{{if .URL}}<a href="{{.URL}}">#{{.Number}}</a>{{else}}#{{.Number}}{{end}} {{.Title}}</li>{{end}}</ul>{{end}}
{{range .C.Pages}}<section>
<h2><a href="{{.URL}}">{{.Path}}</a> {{if .Problem}}<span class="broken">{{.Problem}}</span>{{else}}<span class="ok">ok</span>{{end}}</h2>
<p class="faint">{{if .Status}}{{.Status}}{{else}}no status{{end}} · {{.Took}}</p>
{{if .Errors}}<pre>{{range .Errors}}{{.}}
{{end}}</pre>{{end}}
{{if .Screenshot}}<img src="{{.Screenshot}}" alt="{{.Path}}" loading="lazy">{{end}}
</section>{{end}}
{{with .C.Command}}<section><h2>The command {{if .Problem}}<span class="broken">{{.Problem}}</span>{{else}}<span class="ok">ok</span>{{end}}</h2>
<p class="faint"><code>{{.Command}}</code> · {{.Took}}</p>
{{if .Output}}<pre>{{.Output}}</pre>{{end}}</section>{{end}}
</main></body></html>
`))

// writePages writes the list, and the page of the check only, or of each
// check when only is "". Errors are dropped: the pages are a view, the
// state is what counts.
func writePages(s *state, only string) {
	type row struct {
		ID, Repo, State, Class, When, Commit, Env, What string
	}
	var rows []row
	for _, c := range slices.Backward(s.Checks) {
		what := ""
		if c.State == stateBroken {
			what = c.brokenWhat()
		} else if c.Problem != "" {
			what = c.Problem
		}
		rows = append(rows, row{ID: c.ID, Repo: c.Repo, State: c.State, Class: stateClass(c.State), When: c.At.Local().Format("Jan 2 15:04"), Commit: short(c.Commit), Env: c.Env, What: oneLine(what, 200)})
	}
	var b bytes.Buffer
	if listPage.Execute(&b, rows) == nil {
		_ = writeFile(filepath.Join(pagesDir(), "index.html"), b.Bytes())
	}
	for _, c := range s.Checks {
		if (only != "" && c.ID != only) || !checkIDRe.MatchString(c.ID) || (c.State == stateWaiting && c.Tries == 0) {
			continue
		}
		b.Reset()
		checked := ""
		if !c.Checked.IsZero() {
			checked = c.Checked.Local().Format("Jan 2 15:04:05")
		}
		data := map[string]any{"C": c, "Class": stateClass(c.State), "Deployed": c.At.Local().Format("Jan 2 15:04:05"), "Checked": checked}
		if checkPage.Execute(&b, data) == nil {
			_ = writeFile(filepath.Join(pagesDir(), c.ID, "index.html"), b.Bytes())
		}
	}
}

func stateClass(state string) string {
	switch state {
	case stateOK:
		return "ok"
	case stateBroken, stateError:
		return "broken"
	}
	return "faint"
}
