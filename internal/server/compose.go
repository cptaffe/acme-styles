package server

import (
	"sort"

	"github.com/cptaffe/acme-styles/style"
)

// layerSortKey returns the sort priority for a layer name given the order
// list.  Lower index = higher priority in the order slice, but compose()
// wants higher-priority layers to win in the sweep, so callers sort
// descending by key.
func layerSortKey(order []string, name string) int {
	wildcard := -1
	for i, n := range order {
		if n == "*" {
			wildcard = i
		} else if n == name {
			return i
		}
	}
	if wildcard >= 0 {
		return wildcard
	}
	return len(order)
}

// compose merges all layers into a sorted, non-overlapping list of runs.
// Layers are sorted by their priority in order (lower index = higher
// priority); ties are broken by layer ID (lower ID = higher priority).  Runs from higher-priority layers occlude
// lower-priority ones at overlapping positions.
//
// Runs of names that defined does not hold are skipped, to be transparent
// rather than occlude a lower-priority layer's run: an LSP "namespace"
// token that acme has no colors for should not hide treesitter's "string".
// A nil defined holds every name.
func compose(order []string, layers []*Layer, defined map[string]bool) []style.StyleRun {
	if len(layers) == 0 {
		return nil
	}

	sorted := make([]*Layer, len(layers))
	copy(sorted, layers)
	sort.SliceStable(sorted, func(i, j int) bool {
		ki := layerSortKey(order, sorted[i].Name)
		kj := layerSortKey(order, sorted[j].Name)
		if ki != kj {
			return ki > kj
		}
		return sorted[i].ID < sorted[j].ID
	})
	layers = sorted

	type event struct {
		pos      int
		layerIdx int
		name     string
		isEnd    bool
	}
	var events []event

	for li, l := range layers {
		for _, r := range l.Runs {
			if r.End <= r.Start || defined != nil && !defined[r.Name] {
				continue
			}
			events = append(events, event{r.Start, li, r.Name, false})
			events = append(events, event{r.End, li, r.Name, true})
		}
	}

	if len(events) == 0 {
		return nil
	}

	sort.Slice(events, func(i, j int) bool {
		if events[i].pos != events[j].pos {
			return events[i].pos < events[j].pos
		}
		if events[i].isEnd != events[j].isEnd {
			return events[i].isEnd
		}
		return events[i].layerIdx < events[j].layerIdx
	})

	active := make(map[int]string)
	bestName := func() string {
		best, bestLayer := "", -1
		for lay, name := range active {
			if name != "" && lay > bestLayer {
				best, bestLayer = name, lay
			}
		}
		return best
	}

	var result []style.StyleRun
	curName, curPos := "", 0

	for i := 0; i < len(events); {
		pos := events[i].pos
		if pos > curPos && curName != "" {
			result = append(result, style.StyleRun{Name: curName, Start: curPos, End: pos})
		}
		for i < len(events) && events[i].pos == pos {
			ev := events[i]
			if ev.isEnd {
				delete(active, ev.layerIdx)
			} else {
				active[ev.layerIdx] = ev.name
			}
			i++
		}
		curPos = pos
		curName = bestName()
	}
	return result
}
