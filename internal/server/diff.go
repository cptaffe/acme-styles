package server

import "github.com/cptaffe/acme-styles/style"

// palettesEqual reports whether two palettes have the same named entries
// with identical visual definitions (order-insensitive).
func palettesEqual(a, b []style.PaletteEntry) bool {
	if len(a) != len(b) {
		return false
	}
	bm := make(map[string]style.PaletteEntry, len(b))
	for _, e := range b {
		bm[e.Name] = e
	}
	for _, e := range a {
		be, ok := bm[e.Name]
		if !ok || !e.Equal(be) {
			return false
		}
	}
	return true
}

// diffRuns finds the minimal dirty interval between two sorted,
// non-overlapping run slices.
func diffRuns(old, new []style.StyleRun) (q0, q1 int, changed bool) {
	i, j := 0, 0
	for i < len(old) && j < len(new) && old[i] == new[j] {
		i++
		j++
	}
	if i == len(old) && j == len(new) {
		return 0, 0, false
	}

	ei, ej := len(old)-1, len(new)-1
	for ei >= i && ej >= j && old[ei] == new[ej] {
		ei--
		ej--
	}

	const maxInt = int(^uint(0) >> 1)
	q0 = maxInt
	for _, r := range old[i : ei+1] {
		if r.Start < q0 {
			q0 = r.Start
		}
		if r.End > q1 {
			q1 = r.End
		}
	}
	for _, r := range new[j : ej+1] {
		if r.Start < q0 {
			q0 = r.Start
		}
		if r.End > q1 {
			q1 = r.End
		}
	}
	if q0 == maxInt || q0 >= q1 {
		return 0, 0, false
	}
	return q0, q1, true
}
