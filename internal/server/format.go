package server

import "github.com/cptaffe/acme-styles/style"

// formatAt returns the runs that overlap [q0, q1), with offsets relative to
// q0, as acme's spans file takes them after an address of #q0,#q1.
func formatAt(runs []style.StyleRun, q0, q1 int) string {
	out := make([]style.StyleRun, 0, len(runs))
	for _, r := range runs {
		if r.End <= q0 || r.Start >= q1 {
			continue
		}
		start := r.Start
		if start < q0 {
			start = q0
		}
		end := r.End
		if end > q1 {
			end = q1
		}
		out = append(out, style.StyleRun{Name: r.Name, Start: start - q0, End: end - q0})
	}
	return style.Format(nil, out)
}
