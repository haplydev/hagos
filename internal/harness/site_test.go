package harness

import (
	"os"
	"strings"
	"testing"
)

// The site's Agents & machines section has a tile for each harness. Check
// that they still match the list here.
func TestSiteHarnesses(t *testing.T) {
	data, err := os.ReadFile("../../site/index.html")
	if err != nil {
		t.Fatal(err)
	}
	site := string(data)
	for _, h := range All() {
		if !strings.Contains(site, "<code>-H "+h.Name+"</code>") && !strings.Contains(site, "<code>-H "+h.Kind+"</code>") {
			t.Errorf("site/index.html has no tile with <code>-H %s</code> (or -H %s)", h.Name, h.Kind)
		}
	}
}
