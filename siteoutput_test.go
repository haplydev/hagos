package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"html"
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
var siteOutputStarts = []string{"Opened ", "Pushed", "Posted ", "Updated the PR", "Sent ", "Asked "}

// TestSiteDemoOutput checks the terminal demos in site/index.html against
// the fmt.Print formats in this package.
func TestSiteDemoOutput(t *testing.T) {
	site, err := os.ReadFile("site/index.html")
	if err != nil {
		t.Fatal(err)
	}
	formats := printFormats(t)
	tag := regexp.MustCompile(`<[^>]*>`)
	strs := regexp.MustCompile("`[^`]*`|\"(?:[^\"\\\\\n]|\\\\.)*\"")
	checked := 0
	for _, s := range strs.FindAllString(string(site), -1) {
		s = s[1 : len(s)-1]
		if strings.Contains(s, "${") {
			continue
		}
		line := strings.Join(strings.Fields(html.UnescapeString(tag.ReplaceAllString(s, ""))), " ")
		if !hasAnyPrefix(line, siteOutputStarts) {
			continue
		}
		checked++
		if !slices.ContainsFunc(formats, func(re *regexp.Regexp) bool { return re.MatchString(line) }) {
			t.Errorf("site/index.html shows %q, but hagos never prints that. Copy the real line from its fmt.Printf.", line)
		}
	}
	if checked == 0 {
		t.Error("found no demo output lines in site/index.html; did the demos move?")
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

func hasAnyPrefix(s string, prefixes []string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}
