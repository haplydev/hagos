package usage

import (
	"cmp"
	"io/fs"
	"runtime"
	"slices"
	"sync"
	"time"
)

// planLimits are the limits of every plan. Codex's come from its session
// logs, the others from files of their own.
func planLimits(codex *PlanLimits) []PlanLimits {
	var limits []PlanLimits
	if l, err := LoadClaudeLimits(); err == nil {
		limits = append(limits, l)
	}
	if codex != nil {
		limits = append(limits, *codex)
	}
	if agy, err := LoadAgyLimits(); err == nil {
		limits = append(limits, agy...)
	}
	return limits
}

// LimitsReader reads the plan limits, the same ones as Collect, for a
// program that asks again and again. It reads only the newest Codex logs,
// not the usage cache, and remembers the logs it has read.
type LimitsReader struct {
	mu   sync.Mutex
	logs map[string]limitsLog
}

type limitsLog struct {
	path   string
	size   int64
	mod    time.Time
	parse  func(string) FileUsage
	limits *PlanLimits // nil: the log has none
}

// clockSlack is how much older than its last line a log's time can be, on
// a file system that keeps only whole seconds.
const clockSlack = time.Minute

// Read returns the limits as last seen. Do not change their Windows: the
// next Read can return the same ones.
func (r *LimitsReader) Read(sources []Source) []PlanLimits {
	r.mu.Lock()
	defer r.mu.Unlock()

	return planLimits(r.codex(sources))
}

// codex is the newest limits in the Codex logs. A log has nothing newer
// than its own time, so it reads the newest logs first and stops at the
// logs that are older than the limits it has.
func (r *LimitsReader) codex(sources []Source) *PlanLimits {
	// Only Codex's logs have limits. The folders of the others can be much
	// bigger: do not even look in them.
	var codex []Source
	for _, src := range sources {
		if src.Tool == ToolCodex {
			codex = append(codex, src)
		}
	}

	var logs []limitsLog
	eachLog(codex, func(src Source, path string, info fs.FileInfo) {
		logs = append(logs, limitsLog{path: path, size: info.Size(), mod: info.ModTime(), parse: src.Parse})
	})
	slices.SortFunc(logs, func(a, b limitsLog) int {
		return cmp.Or(b.mod.Compare(a.mod), cmp.Compare(a.path, b.path))
	})

	known := map[string]limitsLog{} // without the logs that are gone
	var newest limitsLog

	// Several at a time: with an API key no log has limits, and the first
	// Read goes through all of them.
	for chunk := range slices.Chunk(logs, runtime.NumCPU()) {
		if newest.limits != nil && chunk[0].mod.Add(clockSlack).Before(newest.limits.Seen) {
			break
		}

		var wg sync.WaitGroup
		for i := range chunk {
			l := &chunk[i]
			if k, ok := r.logs[l.path]; ok && k.size == l.size && k.mod.Equal(l.mod) {
				l.limits = k.limits
				continue
			}
			wg.Go(func() { l.limits = l.parse(l.path).Limits })
		}
		wg.Wait()

		for _, l := range chunk {
			known[l.path] = l
			if l.limits != nil && (newest.limits == nil || newer(l, newest)) {
				newest = l
			}
		}
	}

	r.logs = known
	return newest.limits
}

// newer says if a's limits go before b's. A forked session copies them into
// its own log: then the first path counts, as in Collect.
func newer(a, b limitsLog) bool {
	if a.limits.Seen.Equal(b.limits.Seen) {
		return a.path < b.path
	}
	return a.limits.Seen.After(b.limits.Seen)
}
