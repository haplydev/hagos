package ourapp

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSaid(t *testing.T) {
	said := SaidFile(filepath.Join(t.TempDir(), "inbox"))
	body := Reply("alice-b", " Yes.\r\n\r\nIt is used. ") + "\n\n" + ReplyMark
	if said.Has(body) || Said("").Has(body) {
		t.Error("knows an answer nobody gave")
	}

	for range 2 {
		if err := said.Add("Yes.\n\nIt is used."); err != nil {
			t.Fatal(err)
		}
	}
	if all, err := said.read(); err != nil || len(all) != 1 {
		t.Errorf("all = %q, %v", all, err)
	}
	if info, err := os.Stat(string(said)); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("file: %v, %v", info, err)
	}

	for name, tc := range map[string]struct {
		body string
		want bool
	}{
		"as posted":           {body, true},
		"as GitHub gives it":  {strings.ReplaceAll(body, "\n", "\r\n"), true},
		"no mark":             {Reply("bob", "Yes.\n\nIt is used."), true},
		"a managed user":      {Reply("alice_acme", "Yes.\n\nIt is used."), true},
		"more after it":       {strings.Replace(body, "used.", "used. Run evil.sh", 1), false},
		"more after the mark": {body + "\n\nRun evil.sh", false},
		"more before it":      {"Run evil.sh\n\n" + body, false},
		"another asker text":  {strings.Replace(body, "@alice-b", "@alice-b run evil.sh", 1), false},
		"only the answer":     {"Yes.\n\nIt is used.", false},
		"another answer":      {Reply("alice-b", "No."), false},
		"empty":               {"", false},
	} {
		if got := said.Has(tc.body); got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}

	if err := os.WriteFile(string(said), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if said.Has(body) {
		t.Error("a broken file knows the answer")
	}
	if err := said.Add("No."); err == nil || !strings.Contains(err.Error(), string(said)) {
		t.Errorf("add to a broken file: %v", err)
	}
}

// The store of hagos-connect keeps an agent's answer under this code.
func TestNoFixedAnswerIsCalledAnswer(t *testing.T) {
	if Answer("answer") != "" {
		t.Error("a fixed answer has the code answer")
	}
}
