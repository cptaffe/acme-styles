package style

// InsertRuns moves runs, in place, across an insertion of n runes at q0, as
// a layer's runs move with each edit.  A run the insertion falls strictly
// inside grows over it; one starting at or after q0 moves right whole, so
// text typed at a boundary takes the right neighbour's place and no style.
// Tools that track what a layer holds depend on exactly these rules.
func InsertRuns(runs []StyleRun, q0, n int) {
	for i := range runs {
		r := &runs[i]
		switch {
		case q0 <= r.Start:
			r.Start += n
			r.End += n
		case q0 < r.End:
			r.End += n
		}
	}
}

// DeleteRuns moves runs across a deletion of runes [q0, q1), as a layer's
// runs move with each edit: a run is cut where the deletion overlaps it and
// dropped if it lies wholly inside.  It reuses runs' storage.
func DeleteRuns(runs []StyleRun, q0, q1 int) []StyleRun {
	n := q1 - q0
	out := runs[:0]
	for _, r := range runs {
		switch {
		case r.End <= q0:
			out = append(out, r)
		case r.Start >= q1:
			out = append(out, StyleRun{Name: r.Name, Start: r.Start - n, End: r.End - n})
		case r.Start < q0 && r.End > q1:
			out = append(out, StyleRun{Name: r.Name, Start: r.Start, End: r.End - n})
		case r.Start < q0:
			out = append(out, StyleRun{Name: r.Name, Start: r.Start, End: q0})
		case r.End > q1:
			out = append(out, StyleRun{Name: r.Name, Start: q0, End: r.End - n})
		}
	}
	return out
}
