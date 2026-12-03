package main

import (
	"bytes"
	"image"
	"image/color"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/hanse/agentctl/internal/config"
	"github.com/hanse/agentctl/internal/mux"
)

func TestFit(t *testing.T) {
	for _, c := range []struct{ w, h, cols, rows, wantC, wantR int }{
		{1600, 800, 80, 40, 80, 20}, // wide: as wide as the terminal
		{800, 1600, 80, 40, 38, 38}, // tall: one screen high
		{80, 80, 80, 40, 10, 5},     // small: not made bigger
		{4000, 10, 80, 40, 80, 1},   // never zero rows
	} {
		if gc, gr := fit(c.w, c.h, c.cols, c.rows); gc != c.wantC || gr != c.wantR {
			t.Errorf("fit(%d, %d, %d, %d) = %d, %d, want %d, %d", c.w, c.h, c.cols, c.rows, gc, gr, c.wantC, c.wantR)
		}
	}
}

// red on top, blue under it
func twoColors() image.Image {
	img := image.NewRGBA(image.Rect(0, 0, 160, 160))
	for y := range 160 {
		for x := range 160 {
			if y < 80 {
				img.Set(x, y, color.RGBA{255, 0, 0, 255})
			} else {
				img.Set(x, y, color.RGBA{0, 0, 255, 255})
			}
		}
	}
	return img
}

func TestDrawBlocks(t *testing.T) {
	var b bytes.Buffer
	if err := drawBlocks(&b, twoColors(), 80, 24); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimRight(b.String(), "\n"), "\n")
	if len(lines) != 10 || strings.Count(lines[0], "▀") != 20 {
		t.Fatalf("want 10 lines of 20 blocks, got %d lines, %d blocks", len(lines), strings.Count(lines[0], "▀"))
	}
	if !strings.HasPrefix(lines[0], "\x1b[38;2;255;0;0;48;2;255;0;0m▀") {
		t.Errorf("the top is not red: %q", lines[0][:40])
	}
	if !strings.HasPrefix(lines[9], "\x1b[38;2;0;0;255;48;2;0;0;255m▀") {
		t.Errorf("the bottom is not blue: %q", lines[9][:40])
	}
}

func TestDrawKitty(t *testing.T) {
	var b bytes.Buffer
	if err := drawKitty(&b, twoColors(), 80, 24); err != nil {
		t.Fatal(err)
	}
	if got := b.String(); !strings.HasPrefix(got, "\x1b_Ga=T,f=100,q=2,c=20,r=10,m=0;iVBOR") || !strings.HasSuffix(got, "\x1b\\\n") {
		t.Errorf("not a Kitty picture: %q", got[:min(60, len(got))])
	}
}

type photoMux struct {
	mux.Mux
	did []string
}

func (m *photoMux) Tabs(string) ([]mux.Tab, error) {
	return []mux.Tab{{TabID: "t1", Label: "claude"}, {TabID: "t2", Label: photosTab}}, nil
}
func (m *photoMux) TabClose(id string) error { m.did = append(m.did, "close "+id); return nil }
func (m *photoMux) TabCreate(ws, cwd, label string, _ map[string]string) (*mux.Opened, error) {
	m.did = append(m.did, "tab "+label+" in "+ws+" "+cwd)
	return &mux.Opened{RootPane: mux.Pane{PaneID: "p9"}}, nil
}
func (m *photoMux) PaneRun(pane, cmd string) error {
	m.did = append(m.did, pane+": "+cmd)
	return nil
}

func TestShowPhotos(t *testing.T) {
	m := &photoMux{}
	showPhotos(m, mux.Agent{WorkspaceID: "w1", Cwd: "/wt"}, nil)
	if len(m.did) != 0 {
		t.Fatalf("no photos, but did %v", m.did)
	}
	showPhotos(m, mux.Agent{WorkspaceID: "w1", Cwd: "/wt"}, []string{".agentctl/uploads/a.jpg", ".agentctl/uploads/it's.png"})
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"close t2", "tab photos in w1 /wt", "p9: " + config.ShellQuote(self) + ` show '.agentctl/uploads/a.jpg' '.agentctl/uploads/it'\''s.png'`}
	if !slices.Equal(m.did, want) {
		t.Errorf("got %q\nwant %q", m.did, want)
	}
}
