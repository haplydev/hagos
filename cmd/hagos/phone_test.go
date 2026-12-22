package main

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/haplydev/hagos"
	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/mux"
)

func TestToPhoneGCItemsUsesOwnerName(t *testing.T) {
	items := []gcItem{
		{
			t: &target{
				repo: &git.Repo{
					Primary: "/Users/me/dev/github.com/haplydev/hagos",
					Name:    "hagos",
				},
				path: "/Users/me/dev/github.com/haplydev/hagos/.worktrees/fix-bug",
			},
			reason: "PR #101 merged",
		},
	}
	got := toPhoneGCItems(items)
	if len(got) != 1 {
		t.Fatalf("len = %d, want 1", len(got))
	}
	if got[0].Name != "fix-bug" || got[0].Repo != "haplydev/hagos" || got[0].Why != "PR #101 merged" {
		t.Errorf("got %+v, want Name=fix-bug Repo=haplydev/hagos", got[0])
	}
}

func TestNewPhoneServerServesEmbeddedApp(t *testing.T) {
	a := &app{cfg: config.Default(), h: mux.Herdr{}}
	rm := newPhoneServer(a, nil, nil)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rm.Mux().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET / status = %d, want 200", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "hagos") {
		t.Errorf("GET / body missing expected app content")
	}
}

func TestPhoneAssetsEmbedded(t *testing.T) {
	// Only the web assets at the top level of phone/ belong in the binary.
	files, err := os.ReadDir("../../phone")
	if err != nil {
		t.Fatal(err)
	}
	inputs, err := os.ReadFile("../../phone/build-inputs.txt")
	if err != nil {
		t.Fatal(err)
	}
	buildFiles := strings.Fields(string(inputs))
	for _, file := range files {
		name := file.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		_, err := fs.Stat(hagos.PhoneFiles, "phone/"+name)
		if file.IsDir() || name == "README.md" || name == "build-inputs.txt" || slices.Contains(buildFiles, name) {
			if err == nil {
				t.Errorf("phone/%s should not be served", name)
			}
		} else if err != nil {
			t.Errorf("phone/%s is unaccounted for. List build files in phone/build-inputs.txt and public assets in embed.go", name)
		}
	}
}

func TestPhoneAPNSArgs(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("HAGOS_HERDR_SESSION", "")
	for _, args := range [][]string{
		{"phone", "apns", "--env", "production", "--team-id", "ABCDE12345", "--key-id", "0123456789", "key.p8"},
		{"phone", "apns", "off", "--env", "production"},
		{"phone", "off"},
		{"phone"},
	} {
		o, err := parseArgs(args)
		if err != nil || !slices.Equal(o.args, args) {
			t.Errorf("parseArgs(%v)=%v %v", args, o.args, err)
		}
	}
	for _, args := range [][]string{{"off"}, {"off", "--env", "../etc"}, {"off", "--env", "sandbox", "extra"}, {"--env", "production"}} {
		if phoneAPNS(args) == nil {
			t.Errorf("accepted %v", args)
		}
	}
	if err := phoneAPNS([]string{"off", "--env", "production"}); err != nil {
		t.Fatal(err)
	}
}
