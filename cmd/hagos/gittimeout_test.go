package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os/exec"
	"strconv"
	"strings"
	"testing"
)

// TestGitNetworkCallsHaveTimeout fails when git.Run (no timeout) runs a git
// command that goes over the network or runs the repo's hooks. Those can
// hang: a fetch waits on the network or a password prompt, a merge runs a
// post-merge hook that runs npm install. In the watch service that stops
// every later tick. Use git.RunCtx, which stops after git.Timeout.
//
// It reads only string literals in the call: git.Run(dir, args...) with a
// slice built elsewhere is not checked.
func TestGitNetworkCallsHaveTimeout(t *testing.T) {
	slow := map[string]bool{
		"fetch": true, "push": true, "pull": true, "ls-remote": true, "clone": true, // network
		"merge": true, "rebase": true, "commit": true, "cherry-pick": true, "am": true, // hooks
	}
	out, err := exec.Command("git", "ls-files", "-z", "--cached", "--others", "--exclude-standard", "--", ":/*.go").Output()
	if err != nil {
		t.Skipf("not a git checkout: %v", err)
	}
	statGitIndex()
	fset := token.NewFileSet()
	for name := range strings.SplitSeq(strings.TrimRight(string(out), "\x00"), "\x00") {
		if name == "" || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			continue // removed but not staged; go build reports real errors
		}
		inGit := f.Name.Name == "git"
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) < 2 {
				return true
			}
			switch fn := call.Fun.(type) {
			case *ast.SelectorExpr: // git.Run(...)
				if x, ok := fn.X.(*ast.Ident); !ok || x.Name != "git" || fn.Sel.Name != "Run" {
					return true
				}
			case *ast.Ident: // Run(...) inside package git
				if !inGit || fn.Name != "Run" {
					return true
				}
			default:
				return true
			}
			// The verb is the first argument after global options like
			// -c key=value or -C dir.
			args := call.Args[1:]
			for len(args) >= 2 && (stringLit(args[0]) == "-c" || stringLit(args[0]) == "-C") {
				args = args[2:]
			}
			if len(args) > 0 && slow[stringLit(args[0])] {
				t.Errorf("%s: git %s can hang (network or hooks); use RunCtx, not Run", fset.Position(call.Pos()), stringLit(args[0]))
			}
			return true
		})
	}
}

// stringLit gives the value of a string literal, or "" for anything else.
func stringLit(e ast.Expr) string {
	lit, ok := e.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return ""
	}
	s, _ := strconv.Unquote(lit.Value)
	return s
}
