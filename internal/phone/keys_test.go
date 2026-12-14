package phone

import (
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/haplydev/hagos/internal/mux"
)

// keysMux keeps the keys its agents were sent.
type keysMux struct {
	agentsMux
	sent *[]string
}

func (m keysMux) SendKeys(pane string, keys ...string) error {
	*m.sent = append(*m.sent, keys...)
	return nil
}

// Codex asks some questions while it works and shows "⇧← to answer": the
// phone has to send shift+left, and shift+right to go back to the prompt.
func TestHandleKeys(t *testing.T) {
	var sent []string
	rm := New(Deps{Mux: keysMux{agentsMux{agents: []mux.Agent{{PaneID: "w1:p1", Kind: "codex"}}}, &sent}})
	h := rm.Mux()
	post := func(pane, body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/agents/"+pane+"/keys", strings.NewReader(body)))
		return w
	}

	for _, k := range []string{"shift+left", "shift+right", "enter"} {
		if w := post("w1:p1", `{"keys":["`+k+`"]}`); w.Code != http.StatusOK {
			t.Errorf("%s: %d %s", k, w.Code, w.Body)
		}
	}
	if want := []string{"shift+left", "shift+right", "enter"}; !slices.Equal(sent, want) {
		t.Errorf("sent %v, want %v", sent, want)
	}

	// One key that is not allowed stops them all.
	sent = nil
	for body, want := range map[string]string{
		`{"keys":["shift+left","ctrl+c"]}`: "key not allowed: ctrl+c",
		`{"keys":["Shift+Left"]}`:          "key not allowed: Shift+Left",
		`{"keys":[]}`:                      "no keys",
		`{}`:                               "no keys",
		`not json`:                         "no keys",
	} {
		if w := post("w1:p1", body); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), want) {
			t.Errorf("%s: %d %q, want 400 %q", body, w.Code, w.Body, want)
		}
	}
	if w := post("w9:p9", `{"keys":["enter"]}`); w.Code != http.StatusNotFound {
		t.Errorf("gone agent: %d %s", w.Code, w.Body)
	}
	if len(sent) != 0 {
		t.Errorf("sent %v after errors", sent)
	}
}

// Every button in the phone's key bar is a key the server lets through.
func TestKeyBarKeysAllowed(t *testing.T) {
	page, err := os.ReadFile("../../phone/index.html")
	if err != nil {
		t.Fatal(err)
	}
	line := regexp.MustCompile(`(?m)^const KEYS = (.*);$`).FindSubmatch(page)
	if line == nil {
		t.Fatal("no const KEYS line in phone/index.html")
	}
	keys := regexp.MustCompile(`\["[^"]*", "([^"]*)"\]`).FindAllSubmatch(line[1], -1)
	if len(keys) < 2 {
		t.Fatalf("found %d keys in %s", len(keys), line[1])
	}
	var got []string
	for _, k := range keys {
		got = append(got, string(k[1]))
		if !phoneKeys[string(k[1])] {
			t.Errorf("the key bar has %q, which the server does not allow", k[1])
		}
	}
	for _, k := range []string{"shift+left", "shift+right"} {
		if !slices.Contains(got, k) {
			t.Errorf("the key bar has no %s button: %v", k, got)
		}
	}
}
