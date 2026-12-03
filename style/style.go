// Package style defines the spans that acme-styles' layers hold, and the
// form in which they are written: acme's spans file's.
package style

import (
	"fmt"
	"strings"
)

// StyleRun is a named span.  Start and End are file-absolute rune
// offsets; End is exclusive.
type StyleRun struct {
	Name  string
	Start int
	End   int // exclusive
}

// Format returns runs as lines of a spans file: "start length name".
func Format(runs []StyleRun) string {
	var sb strings.Builder
	for _, r := range runs {
		fmt.Fprintf(&sb, "%d %d %s\n", r.Start, r.End-r.Start, r.Name)
	}
	return sb.String()
}
