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
// terminal demo on the site that starts like this must be a line the code
// really prints (with other values), so the demos do not drift from the code.
var siteOutputStarts = []string{"Opened ", "Pushed", "Posted ", "Updated the PR", "Sent ", "Asked ", "Queued ", "Removing ", "Kept "}

// TestSiteDemoOutput checks the terminal demos in site/index.html against
// the fmt.Print formats in this package.
func TestSiteDemoOutput(t *testing.T) {
	site, err := os.ReadFile("../../site/index.html")
	if err != nil {
		t.Fatal(err)
	}
	formats := printFormats(t)
	tag := regexp.MustCompile(`<[^>]*>`)
	strs := regexp.MustCompile("`[^`]*`|\"(?:[^\"\\\\\n]|\\\\.)*\"")
	// ${...} in a JS template is a value, as a verb is in a format.
	value := regexp.MustCompile(`\$\{[^}]*\}`)
	clean := func(s string) string {
		s = value.ReplaceAllString(s, "X")
		s = strings.Join(strings.Fields(html.UnescapeString(tag.ReplaceAllString(s, ""))), " ")
		return strings.TrimPrefix(s, "⎿ ") // what a command printed, in an agent's chat
	}
	printed := func(line string) bool {
		return slices.ContainsFunc(formats, func(re *regexp.Regexp) bool { return re.MatchString(line) })
	}
	isOutput := func(line string) bool {
		return slices.ContainsFunc(siteOutputStarts, func(p string) bool { return strings.HasPrefix(line, p) })
	}
	checked := 0
	for _, s := range strs.FindAllString(string(site), -1) {
		line := clean(s[1 : len(s)-1])
		if !isOutput(line) {
			continue
		}
		checked++
		if !printed(line) {
			t.Errorf("site/index.html shows %q, but hagos never prints that. Copy the real line from its fmt.Printf.", line)
		}
	}
	// Static <pre> blocks: one printed line may be wrapped over several
	// lines there, so also try it joined with the lines after it.
	pre := regexp.MustCompile(`(?s)<pre[^>]*>(.*?)</pre>`)
	checkedPre := 0
	for _, m := range pre.FindAllStringSubmatch(string(site), -1) {
		lines := strings.Split(m[1], "\n")
		for i := range lines {
			line := clean(lines[i])
			if !isOutput(line) {
				continue
			}
			checkedPre++
			ok := printed(line)
			for j := i + 1; !ok && j < len(lines) && j < i+4; j++ {
				next := clean(lines[j])
				if next == "" || strings.HasPrefix(next, "$ ") || isOutput(next) {
					break
				}
				line += " " + next
				ok = printed(line)
			}
			if !ok {
				t.Errorf("a <pre> in site/index.html shows %q, but hagos never prints that. Copy the real line from its fmt.Printf.", clean(lines[i]))
			}
		}
	}
	if checked == 0 {
		t.Error("found no demo output lines in JS strings in site/index.html; did the demos move?")
	}
	if checkedPre == 0 {
		t.Error("found no demo output lines in <pre> blocks in site/index.html; did the demos move?")
	}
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
