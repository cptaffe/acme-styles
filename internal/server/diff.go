package server

import "github.com/cptaffe/acme-styles/style"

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

// insertSpans moves runs across an insertion of n runes at q0 as acme moves
// a window's spans: text inserted inside a run splits it and has no name.
func insertSpans(runs []style.StyleRun, q0, n int) []style.StyleRun {
	out := make([]style.StyleRun, 0, len(runs)+1)
	for _, r := range runs {
		switch {
		case q0 <= r.Start:
			out = append(out, style.StyleRun{Name: r.Name, Start: r.Start + n, End: r.End + n})
		case q0 < r.End:
			out = append(out, style.StyleRun{Name: r.Name, Start: r.Start, End: q0},
				style.StyleRun{Name: r.Name, Start: q0 + n, End: r.End + n})
		default:
			out = append(out, r)
		}
	}
	return out
}
