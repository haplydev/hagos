package main

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"image"
	"image/color"
	_ "image/gif"
	_ "image/jpeg"
	"image/png"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"github.com/hanse/agentctl/internal/config"
	"github.com/hanse/agentctl/internal/mux"
)

// agentctl show draws pictures in the terminal. A terminal that knows the
// Kitty graphics protocol (Ghostty, Kitty, WezTerm; Herdr passes it on) gets
// the real picture. Any other gets it in half blocks, two pixels a letter.

// photosTab is the tab that shows the pictures an agent got.
const photosTab = "photos"

var photosMu sync.Mutex

// showPhotos draws the agent's new pictures in a "photos" tab of its
// workspace, so they can be seen at the desk too. The tab does not take the
// focus. An older photos tab is closed first.
func showPhotos(h mux.Mux, ag mux.Agent, rels []string) {
	if len(rels) == 0 || ag.WorkspaceID == "" {
		return
	}
	// One at a time: two replies close together must not both make a tab.
	photosMu.Lock()
	defer photosMu.Unlock()
	if tabs, err := h.Tabs(ag.WorkspaceID); err == nil {
		for _, t := range tabs {
			if t.Label == photosTab {
				_ = h.TabClose(t.TabID)
			}
		}
	}
	tab, err := h.TabCreate(ag.WorkspaceID, ag.Cwd, photosTab, nil)
	if err != nil {
		return
	}
	_ = h.PaneRun(tab.RootPane.PaneID, showCommand(rels))
}

// showCommand runs this agentctl, as the shell of the tab may find another
// one on its PATH, or none.
func showCommand(files []string) string {
	self, err := os.Executable()
	if err != nil {
		self = "agentctl"
	}
	var cmd strings.Builder
	cmd.WriteString(config.ShellQuote(self))
	cmd.WriteString(" show")
	for _, f := range files {
		cmd.WriteString(" ")
		cmd.WriteString(config.ShellQuote(f))
	}
	return cmd.String()
}

// show is agentctl show [--blocks] <picture>...
func show(files []string, blocks bool) error {
	if len(files) == 0 {
		return errors.New("usage: agentctl show [--blocks] <picture>...")
	}
	cols, rows := termSize()
	kitty := !blocks && kittyGraphics()
	var failed error
	for _, f := range files {
		img, err := readPicture(f)
		if err != nil {
			fmt.Fprintf(os.Stderr, "could not show %s: %v\n", f, err)
			failed = errors.New("could not show all the pictures")
			continue
		}
		fmt.Println(f)
		if kitty {
			err = drawKitty(os.Stdout, img, cols, rows)
		} else {
			err = drawBlocks(os.Stdout, img, cols, rows)
		}
		if err != nil {
			return err
		}
	}
	return failed
}

// readPicture decodes a jpg, png or gif. Go cannot read the others (webp,
// heic), so sips, which every Mac has, makes a png of them first.
func readPicture(path string) (image.Image, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err == nil {
		return img, nil
	}
	tmp, terr := os.CreateTemp("", "agentctl-show-*.png")
	if terr != nil {
		return nil, err
	}
	tmp.Close()
	defer os.Remove(tmp.Name())
	if exec.Command("sips", "-s", "format", "png", path, "--out", tmp.Name()).Run() != nil {
		return nil, fmt.Errorf("not a picture this can read (%s)", strings.TrimPrefix(filepath.Ext(path), "."))
	}
	f, terr := os.Open(tmp.Name())
	if terr != nil {
		return nil, err
	}
	defer f.Close()
	img, _, err = image.Decode(f)
	return img, err
}

// termSize is the terminal's size in letters, 80x24 when there is none.
func termSize() (cols, rows int) {
	cols, rows = 80, 24
	tty, err := os.Open("/dev/tty")
	if err != nil {
		return
	}
	defer tty.Close()
	cmd := exec.Command("stty", "size")
	cmd.Stdin = tty
	out, err := cmd.Output()
	if err != nil {
		return
	}
	var r, c int
	if n, _ := fmt.Sscan(string(out), &r, &c); n == 2 && r > 0 && c > 0 {
		cols, rows = c, r
	}
	return
}

// kittyQuery asks the terminal to load a picture of one pixel without
// showing it, and then what kind of terminal it is. Every terminal answers
// the second; only one with Kitty graphics answers the first.
const kittyQuery = "\x1b_Gi=31,s=1,v=1,a=q,t=d,f=24;AAAA\x1b\\\x1b[c"

// kittyGraphics says if the terminal draws Kitty graphics.
func kittyGraphics() bool {
	if fi, err := os.Stdout.Stat(); err != nil || fi.Mode()&os.ModeCharDevice == 0 {
		return false
	}
	tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return false
	}
	defer tty.Close()
	stty := func(args ...string) (string, error) {
		cmd := exec.Command("stty", args...)
		cmd.Stdin = tty
		out, err := cmd.Output()
		return strings.TrimSpace(string(out)), err
	}
	old, err := stty("-g")
	if err != nil {
		return false
	}
	// No echo, and a read gives up after half a second.
	if _, err := stty("raw", "-echo", "min", "0", "time", "5"); err != nil {
		return false
	}
	defer stty(old)
	if _, err := io.WriteString(tty, kittyQuery); err != nil {
		return false
	}
	var got []byte
	buf := make([]byte, 256)
	for len(got) < 4096 {
		n, err := tty.Read(buf)
		if n == 0 || err != nil {
			break
		}
		got = append(got, buf[:n]...)
		if kittyAnswer(got) || bytes.Contains(got, []byte("\x1b[?")) && got[len(got)-1] == 'c' {
			break
		}
	}
	return kittyAnswer(got)
}

func kittyAnswer(got []byte) bool { return bytes.Contains(got, []byte("_Gi=31;OK")) }

// fit gives the size in letters for a picture of w x h pixels: at most its
// own size, as wide as the terminal, and not higher than one screen. A
// letter is taken to be twice as high as wide.
func fit(w, h, cols, rows int) (c, r int) {
	c = min(cols, max(1, w/8))
	r = max(1, c*h/w/2)
	if most := max(1, rows-2); r > most {
		r = most
		c = max(1, r*2*w/h)
	}
	return c, r
}

// drawKitty sends the picture as a png, in pieces of 4096 letters as the
// protocol wants.
func drawKitty(w io.Writer, img image.Image, cols, rows int) error {
	b := img.Bounds()
	c, r := fit(b.Dx(), b.Dy(), cols, rows)
	// More pixels than the terminal can show only make it slow.
	if most := 1600; b.Dx() > most || b.Dy() > most {
		s := float64(most) / float64(max(b.Dx(), b.Dy()))
		img = shrink(img, max(1, int(float64(b.Dx())*s)), max(1, int(float64(b.Dy())*s)))
	}
	var data bytes.Buffer
	if err := png.Encode(&data, img); err != nil {
		return err
	}
	enc := base64.StdEncoding.EncodeToString(data.Bytes())
	var out strings.Builder
	head := fmt.Sprintf("a=T,f=100,q=2,c=%d,r=%d,", c, r)
	for len(enc) > 0 {
		n := min(4096, len(enc))
		more := 1
		if n == len(enc) {
			more = 0
		}
		fmt.Fprintf(&out, "\x1b_G%sm=%d;%s\x1b\\", head, more, enc[:n])
		head, enc = "", enc[n:]
	}
	out.WriteString("\n")
	_, err := io.WriteString(w, out.String())
	return err
}

// drawBlocks draws the picture with ▀: the letter's color is the pixel on
// top, its background the pixel under it.
func drawBlocks(w io.Writer, img image.Image, cols, rows int) error {
	b := img.Bounds()
	c, r := fit(b.Dx(), b.Dy(), cols, rows)
	small := shrink(img, c, r*2)
	var out strings.Builder
	for y := 0; y < r*2; y += 2 {
		for x := range c {
			t, u := small.RGBAAt(x, y), small.RGBAAt(x, y+1)
			fmt.Fprintf(&out, "\x1b[38;2;%d;%d;%d;48;2;%d;%d;%dm▀", t.R, t.G, t.B, u.R, u.G, u.B)
		}
		out.WriteString("\x1b[0m\n")
	}
	_, err := io.WriteString(w, out.String())
	return err
}

// shrink makes img w x h pixels. Each new pixel is the mean of the ones it
// covers. What shows through the picture is black.
func shrink(img image.Image, w, h int) *image.RGBA {
	b := img.Bounds()
	out := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		y0, y1 := b.Min.Y+y*b.Dy()/h, b.Min.Y+(y+1)*b.Dy()/h
		y1 = max(y1, y0+1)
		for x := range w {
			x0, x1 := b.Min.X+x*b.Dx()/w, b.Min.X+(x+1)*b.Dx()/w
			x1 = max(x1, x0+1)
			// At most 8 x 8 of them: enough for the eye, and fast.
			sx, sy := max(1, (x1-x0)/8), max(1, (y1-y0)/8)
			var rs, gs, bs, n uint64
			for py := y0; py < y1; py += sy {
				for px := x0; px < x1; px += sx {
					// Already multiplied by the alpha, so see-through is black.
					r, g, bl, _ := img.At(px, py).RGBA()
					rs, gs, bs, n = rs+uint64(r), gs+uint64(g), bs+uint64(bl), n+1
				}
			}
			out.SetRGBA(x, y, color.RGBA{uint8(rs / n >> 8), uint8(gs / n >> 8), uint8(bs / n >> 8), 255})
		}
	}
	return out
}
