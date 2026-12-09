package phone

import (
	"slices"
	"strings"
	"sync"

	"github.com/haplydev/hagos/internal/mux"
)

// herdr reads an agent's history only while it is idle. While it works we
// get the visible screen and no more, so the app would show one screen of a
// long run. Scrollback keeps what we have seen of each agent's screen, and
// the watch loop reads working agents often, so the app can show all of it.

const (
	scrollbackMax = 1000 // lines kept per agent
	anchorLines   = 3    // lines that must be the same to join two reads
)

// The line put where a read did not reach back to the last one.
const gapLine = "\x1b[2m⋯ some output was missed here\x1b[0m"

type screenLine struct {
	raw   string // with the terminal's colors
	plain string
}

// Scrollback buffers per-pane screen history across polling reads.
type Scrollback struct {
	h     mux.Mux
	mu    sync.Mutex
	panes map[string][]screenLine
}

// NewScrollback creates a Scrollback backed by h.
func NewScrollback(h mux.Mux) *Scrollback {
	return &Scrollback{h: h, panes: map[string][]screenLine{}}
}

// Read reads pane's screen, adds it to what we have, and returns all of it.
func (s *Scrollback) Read(pane string, working bool) (string, error) {
	var out []byte
	var err error
	if !working {
		out, err = s.h.ReadScreen(pane, true, true)
	}
	if working || err != nil {
		// herdr only reads history while the agent is idle; while it works,
		// the visible screen is what we can get.
		out, err = s.h.ReadScreen(pane, false, true)
	}
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	lines := mergeScreen(s.panes[pane], screenLines(string(out)))
	s.panes[pane] = lines
	raw := make([]string, len(lines))
	for i, l := range lines {
		raw[i] = l.raw
	}
	// herdr ends each colored run with a reset, but a join can put two reads
	// next to each other, so no color may run on to the next line.
	return strings.Join(raw, "\x1b[0m\n"), nil
}

// Follow reads the agents that work, so their output is kept even when
// nobody looks, and forgets agents that are gone.
func (s *Scrollback) Follow(agents []mux.Agent) {
	live := map[string]bool{}
	for _, ag := range agents {
		live[ag.PaneID] = true
		if ag.AgentStatus == "working" {
			_, _ = s.Read(ag.PaneID, true)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for pane := range s.panes {
		if !live[pane] {
			delete(s.panes, pane)
		}
	}
}

func screenLines(text string) []screenLine {
	text = strings.TrimSuffix(text, "\n")
	var out []screenLine
	for raw := range strings.SplitSeq(text, "\n") {
		raw = strings.TrimSuffix(raw, "\r")
		plain := ""
		if l := ParseANSI(raw); len(l) > 0 {
			plain = strings.TrimRight(l[0].String(), " ")
		}
		out = append(out, screenLine{raw, plain})
	}
	return out
}

// mergeScreen adds a new read of a screen to the lines seen before. It finds
// where the top of the new read is in the old lines, and puts the new read
// there: the screen is redrawn as the agent works, so what is still on it
// is newer than what we had. When the top is not found, the agent wrote more
// than a screen since the last read, and a gap line goes between them.
func mergeScreen(old, cur []screenLine) []screenLine {
	var out []screenLine
	// The top half of the screen is the agent's output; the bottom can be
	// its input box and status, which are in the old lines too.
	for k := 0; k < len(cur)/2 && out == nil; k++ {
		if s := cur[k].plain; strings.TrimSpace(s) == "" || ruleLine.MatchString(s) {
			continue
		}
		// Lines can repeat, so take the place where most lines are the same.
		best, at := 0, -1
		for j := range slices.Backward(old) {
			if n := sameLines(old[j:], cur[k:]); n > best {
				best, at = n, j
			}
		}
		if best >= min(anchorLines, len(cur)-k) {
			out = append(old[:at:at], cur[k:]...)
		}
	}
	if out == nil {
		out = cur
		if len(old) > 0 {
			// The input box and status at the bottom of both reads are only
			// needed once.
			n := len(old)
			for i := len(cur) - 1; i >= 0 && n > 0 && old[n-1].plain == cur[i].plain; i-- {
				n--
			}
			out = append(append(old[:n:n], screenLine{gapLine, "⋯"}), cur...)
		}
	}
	if len(out) > scrollbackMax {
		out = out[len(out)-scrollbackMax:]
	}
	return out
}

// sameLines counts the lines a and b start with that are the same.
func sameLines(a, b []screenLine) int {
	n := 0
	for n < len(a) && n < len(b) && a[n].plain == b[n].plain {
		n++
	}
	return n
}
