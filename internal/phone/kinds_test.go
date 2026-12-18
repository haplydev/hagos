package phone

import (
	"os"
	"regexp"
	"testing"

	"github.com/haplydev/hagos/internal/harness"
)

// Every harness gets a logo in the phone app. Without one, Kind shows the
// Herdr kind as a gray text tag ("pi").
func TestKindIcons(t *testing.T) {
	data, err := os.ReadFile("../../phone/src/icons.ts")
	if err != nil {
		t.Fatal(err)
	}
	icons := map[string]bool{}
	for _, m := range regexp.MustCompile(`(?m)^  (\w+):`).FindAllStringSubmatch(string(data), -1) {
		icons[m[1]] = true
	}
	for _, h := range harness.All() {
		if !icons[h.Kind] {
			t.Errorf("no icon for %s (kind %q) in phone/src/icons.ts", h.Name, h.Kind)
		}
	}
}
