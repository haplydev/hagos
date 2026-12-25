package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"html"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// siteOutputStarts are how lines of hagos's own output start. A line in a
// terminal demo on the site, or in a post for social media, that starts like
// this must be a line the code really prints (with other values), so the demos
// do not drift from the code.
var siteOutputStarts = []string{"Opened ", "Pushed", "Posted ", "Updated the PR", "Sent ", "Asked ", "Queued ", "Removing ", "Kept ", "Saved the work in "}

// TestSiteDemoOutput checks the terminal demos in site/index.html against
// the fmt.Print formats in this package.
func TestSiteDemoOutput(t *testing.T) {
	site, err := os.ReadFile("../../site/index.html")
	if err != nil {
		t.Fatal(err)
	}
	demo := demoOutput{file: "site/index.html", formats: printFormats(t)}

	checked := 0
	strs := regexp.MustCompile("`[^`]*`|\"(?:[^\"\\\\\n]|\\\\.)*\"")
	for _, s := range strs.FindAllString(string(site), -1) {
		checked += demo.check(t, []string{s[1 : len(s)-1]})
	}
	if checked == 0 {
		t.Error("found no demo output lines in JS strings in site/index.html; did the demos move?")
	}

	checkedPre := 0
	pre := regexp.MustCompile(`(?s)<pre[^>]*>(.*?)</pre>`)
	for _, m := range pre.FindAllStringSubmatch(string(site), -1) {
		checkedPre += demo.check(t, strings.Split(m[1], "\n"))
	}
	if checkedPre == 0 {
		t.Error("found no demo output lines in <pre> blocks in site/index.html; did the demos move?")
	}
}

// TestSocialDemoOutput checks the terminals in the posts for social media
// (make social) the same way: the .term boxes in the HTML of a scene, and the
// strings its script puts in them.
func TestSocialDemoOutput(t *testing.T) {
	files, err := filepath.Glob("../../assets/social/scenes/*.html")
	if err != nil {
		t.Fatal(err)
	}
	formats := printFormats(t)
	box := regexp.MustCompile(`(?s)<div class="term">(.*?)</div>`)
	str := regexp.MustCompile(`'(?:[^'\\\n]|\\.)*'`)

	checked := 0
	for _, file := range files {
		scene, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		demo := demoOutput{file: strings.TrimPrefix(file, "../../"), formats: formats}

		page, script, _ := strings.Cut(string(scene), "<script")
		for _, m := range box.FindAllStringSubmatch(page, -1) {
			checked += demo.check(t, strings.Split(m[1], "\n"))
		}
		for _, s := range str.FindAllString(script, -1) {
			checked += demo.check(t, strings.Split(s[1:len(s)-1], `\n`))
		}
	}
	if checked == 0 {
		t.Error("found no demo output lines in assets/social/scenes; did they move?")
	}
}

// demoOutput checks what a page shows as hagos's output against the formats
// of printFormats.
type demoOutput struct {
	file    string
	formats []*regexp.Regexp
}

var (
	demoTag = regexp.MustCompile(`<[^>]*>`)
	// ${...} in a JS template is a value, as a verb is in a format.
	demoValue = regexp.MustCompile(`\$\{[^}]*\}`)
)

// clean is the text of a line without its HTML.
func (d demoOutput) clean(s string) string {
	s = demoValue.ReplaceAllString(s, "X")
	s = strings.Join(strings.Fields(html.UnescapeString(demoTag.ReplaceAllString(s, ""))), " ")
	return strings.TrimPrefix(s, "⎿ ") // what a command printed, in an agent's chat
}

func (d demoOutput) printed(line string) bool {
	return slices.ContainsFunc(d.formats, func(re *regexp.Regexp) bool { return re.MatchString(line) })
}

func (d demoOutput) isOutput(line string) bool {
	return slices.ContainsFunc(siteOutputStarts, func(p string) bool { return strings.HasPrefix(line, p) })
}

// check fails for each line that starts like hagos's output but is not a line
// hagos prints, and gives how many lines it checked. One printed line may be
// wrapped over several lines, so it also tries it joined with the ones after it.
func (d demoOutput) check(t *testing.T, lines []string) int {
	t.Helper()

	checked := 0
	for i := range lines {
		first := d.clean(lines[i])
		if !d.isOutput(first) {
			continue
		}
		checked++

		line, ok := first, d.printed(first)
		for j := i + 1; !ok && j < len(lines) && j < i+6; j++ {
			next := d.clean(lines[j])
			if next == "" || strings.HasPrefix(next, "$ ") || d.isOutput(next) {
				break
			}
			line += " " + next
			ok = d.printed(line)
		}
		if !ok {
			t.Errorf("%s shows %q, but hagos never prints that. Copy the real line from its fmt.Printf.", d.file, first)
		}
	}
	return checked
}

// TestSitePlugins checks that the site lists each plugin that comes with
// Hagos, no other one, and counts them right.
func TestSitePlugins(t *testing.T) {
	site, err := os.ReadFile("../../site/index.html")
	if err != nil {
		t.Fatal(err)
	}

	var shown []string
	for _, m := range regexp.MustCompile(`id="plugin-([^"]+)"`).FindAllSubmatch(site, -1) {
		shown = append(shown, string(m[1]))
	}
	slices.Sort(shown)

	if want := slices.Sorted(maps.Keys(bundledPlugins)); !slices.Equal(shown, want) {
		t.Errorf("site/index.html lists the plugins %v, Hagos comes with %v", shown, want)
	}
	if want := fmt.Sprintf("%d plugins come with it", len(bundledPlugins)); !strings.Contains(string(site), want) {
		t.Errorf("site/index.html should say %q", want)
	}
}

// printFormats gives a regexp for each string literal passed to a fmt print
// call in this package's own files that starts with text: verbs match
// any text, spaces and newlines match any run of space.
func printFormats(t *testing.T) []*regexp.Regexp {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	verb := regexp.MustCompile(`%(\[\d+\])?[-+# 0-9.]*[a-zA-Z%]`)
	var res []*regexp.Regexp
	fset := token.NewFileSet()
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if x, ok := sel.X.(*ast.Ident); !ok || x.Name != "fmt" || !strings.Contains(sel.Sel.Name, "rint") {
				return true
			}
			for _, a := range call.Args {
				lit, ok := a.(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					continue
				}
				s, err := strconv.Unquote(lit.Value)
				if err != nil {
					continue
				}
				s = strings.Join(strings.Fields(s), " ")
				if loc := verb.FindStringIndex(s); s == "" || loc != nil && loc[0] == 0 {
					continue // "%s" alone would match any line
				}
				var b strings.Builder
				last := 0
				for _, m := range verb.FindAllStringIndex(s, -1) {
					b.WriteString(regexp.QuoteMeta(s[last:m[0]]))
					if s[m[1]-1] == '%' {
						b.WriteString("%")
					} else {
						b.WriteString(".+")
					}
					last = m[1]
				}
				b.WriteString(regexp.QuoteMeta(s[last:]))
				res = append(res, regexp.MustCompile("^"+b.String()+"$"))
			}
			return true
		})
	}
	return res
}
