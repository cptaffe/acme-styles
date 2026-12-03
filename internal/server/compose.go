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

// mergePalettes is the master palette and each layer's entries of names
// it has not seen.  Acme takes no palette, so the first definition of a
// name serves only to say the name is defined.
func mergePalettes(master []style.PaletteEntry, layers []*Layer) []style.PaletteEntry {
	out := append([]style.PaletteEntry{}, master...)
	seen := make(map[string]bool, len(out))
	for _, e := range out {
		seen[e.Name] = true
	}
	for _, l := range layers {
		for _, e := range l.Palette {
			if !seen[e.Name] {
				seen[e.Name] = true
				out = append(out, e)
			}
		}
	}
	return out
}

// compose merges the master palette with all layers and produces a sorted,
// non-overlapping list of style runs.  Layers are sorted by their priority
// in order (lower index = higher priority); ties are broken by layer ID
// (lower ID = higher priority).  Runs from higher-priority layers occlude
// lower-priority ones at overlapping positions.
func compose(master []style.PaletteEntry, order []string, layers []*Layer) ([]style.PaletteEntry, []style.StyleRun) {
	if len(layers) == 0 {
		return master, nil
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

	palette := mergePalettes(master, layers)

	// Runs of undefined names are skipped, to be transparent rather than
	// occlude a lower-priority layer's run.  For example, an LSP "namespace"
	// token that has no palette entry should not hide treesitter's "string".
	paletteNames := make(map[string]bool, len(palette))
	for _, e := range palette {
		paletteNames[e.Name] = true
	}

	type event struct {
		pos      int
		layerIdx int
		name     string
		isEnd    bool
	}
	var events []event

	for li, l := range layers {
		for _, r := range l.Runs {
			if r.End <= r.Start || !paletteNames[r.Name] {
				continue
			}
			events = append(events, event{r.Start, li, r.Name, false})
			events = append(events, event{r.End, li, r.Name, true})
		}
	}

	if len(events) == 0 {
		return palette, nil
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
	return palette, result
}
