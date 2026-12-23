package manifest

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"strings"
	"syscall"
	"testing"
)

func TestPnpmPackages(t *testing.T) {
	yaml := `# a comment
packages:
  - 'packages/**/*'
  - "apps/*"   # the apps
  - example
- top-level
publicHoistPattern:
  - '*types*'
`
	got := pnpmPackages(bufio.NewScanner(strings.NewReader(yaml)))
	if strings.Join(got, ",") != "packages/**/*,apps/*,example,top-level" {
		t.Errorf("got %q", got)
	}
}

func TestCheckoutReadFailuresRetry(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()

	for _, cause := range []error{syscall.EACCES, syscall.EIO} {
		err := &os.PathError{Op: "open", Path: "package.json", Err: cause}
		if invalidCheckoutPath(root, err) {
			t.Errorf("%v should fail the scan", err)
		}
	}
}

// A private field of the wrong type does not hide the rest of the file.
func TestPrivate(t *testing.T) {
	git := func(_ context.Context, _, stdin string, args ...string) (string, error) {
		if args[0] == "ls-tree" {
			return "package.json\x00a/package.json\x00b/package.json\x00", nil
		}
		var out strings.Builder
		for line := range strings.Lines(stdin) {
			body := map[string]string{
				"c1:package.json":   `{"name":"root","private":true}`,
				"c1:a/package.json": `{"name":"a","private":"true"}`,
				"c1:b/package.json": `{"name":"b"}`,
			}[strings.TrimSpace(line)]
			fmt.Fprintf(&out, "0 blob %d\n%s\n", len(body), body)
		}
		return out.String(), nil
	}

	got, _, err := Read(t.Context(), git, "", "c1")
	if err != nil || len(got) != 3 || got[0].Private != true || got[1].Name != "a" || got[1].Private == true || got[2].Private != nil {
		t.Errorf("got %+v, %v", got, err)
	}
}
