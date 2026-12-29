package main

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// commit_id pins a review to the inspected commit, but GitHub can still
// count it after a push. Require positive evidence from classic protection
// or an active ruleset on this ref. Ref.rules includes organization rules.
const reviewRuleFields = `
  branchProtectionRule { dismissesStaleReviews }
  rules(first: 100) {
    nodes { type parameters { ... on PullRequestParameters { dismissStaleReviewsOnPush } } }
  }`

type reviewRules struct {
	Name                 string
	BranchProtectionRule struct{ DismissesStaleReviews bool }
	Rules                struct {
		Nodes []struct {
			Type       string
			Parameters struct{ DismissStaleReviewsOnPush bool }
		}
	}
}

func (r reviewRules) dismissesStale() bool {
	if r.BranchProtectionRule.DismissesStaleReviews {
		return true
	}
	for _, rule := range r.Rules.Nodes {
		if rule.Type == "PULL_REQUEST" && rule.Parameters.DismissStaleReviewsOnPush {
			return true
		}
	}
	return false
}

type reviewRepo struct{ name, github string }

// doctor has 30 seconds for the whole plugin. Ask about the default
// branches in batches, including apps that have no open Ripple PR.
func (w *world) doctorRules(ctx context.Context, apps []reviewRepo) []doctorLine {
	var lines []doctorLine
	for batch := range slices.Chunk(apps, 50) {
		var query strings.Builder
		query.WriteString("query {")
		for i, app := range batch {
			owner, name, _ := strings.Cut(app.github, "/")
			fmt.Fprintf(&query, " r%d: repository(owner: %q, name: %q) { defaultBranchRef { name %s } }", i, owner, name, reviewRuleFields)
		}
		query.WriteString(" }")

		out, err := w.run(ctx, "", "", "gh", "api", "graphql", "--hostname", "github.com", "-f", "query="+query.String())
		var res struct {
			Data   map[string]struct{ DefaultBranchRef reviewRules }
			Errors []struct {
				Path []any
			}
		}
		// gh exits nonzero for partial answers too. A repo the active
		// login cannot read must not hide the results for the others.
		if parseErr := json.Unmarshal([]byte(out), &res); parseErr != nil || (err != nil && len(res.Errors) == 0) {
			res.Data = nil
		}
		for _, problem := range res.Errors {
			if len(problem.Path) == 0 {
				res.Data = nil
				break
			}
			alias, _ := problem.Path[0].(string)
			delete(res.Data, alias)
		}
		for i, app := range batch {
			name := app.name
			ref := res.Data[fmt.Sprintf("r%d", i)].DefaultBranchRef
			switch {
			case ref.Name == "":
				text := name + ": cannot read default branch approval rules"
				if err != nil {
					text += ": " + err.Error()
				}
				lines = append(lines, doctorLine{Text: text, Fix: "check the active gh login's access to branch rules on github.com"})
			case !ref.dismissesStale():
				lines = append(lines, doctorLine{Text: name + ": cannot confirm that " + ref.Name + " dismisses stale approvals",
					Fix: "enable Dismiss stale pull request approvals when new commits are pushed in Settings → Rules or Branches"})
			default:
				lines = append(lines, doctorLine{OK: true, Text: name + ": " + ref.Name + " dismisses stale approvals on push"})
			}
		}
	}
	return lines
}
