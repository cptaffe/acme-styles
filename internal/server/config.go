package server

import (
	"strconv"
	"strings"
	"unicode"

	"github.com/cptaffe/acme-styles/style"
)

// Config holds the values parsed from the styles file.
type Config struct {
	// LayerOrder lists layer names from highest priority (index 0) to
	// lowest.  A "*" entry is the wildcard slot for layers not explicitly
	// named; omitting "*" places unnamed layers at highest priority.
	LayerOrder []string
}

// ParseConfig parses the styles file into a Config.  Its "@ name" lines
// give the layer order; other lines, such as the palette lines that once
// gave colors, which are now acme's, are ignored.
func ParseConfig(content string) Config {
	var cfg Config
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "@") {
			continue
		}
		if name := strings.TrimSpace(line[1:]); name != "" {
			cfg.LayerOrder = append(cfg.LayerOrder, name)
		}
	}
	return cfg
}

// ParseSpans parses lines of a spans file, "start length name"; other
// lines are ignored.
func ParseSpans(content string) []style.StyleRun {
	var runs []style.StyleRun
	for _, line := range strings.Split(content, "\n") {
		if r, ok := parseRunLine(line); ok {
			runs = append(runs, r)
		}
	}
	return runs
}

// definedNames returns the names given colors in data, lines of
// theme(7): acme's styles files.
func definedNames(data []byte) map[string]bool {
	names := make(map[string]bool)
	for _, line := range strings.Split(string(data), "\n") {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		name := strings.TrimPrefix(f[0], ":")
		if name != "" && unicode.IsLetter(rune(name[0])) {
			names[name] = true
		}
	}
	return names
}

// parseRunLine parses "start length name".
func parseRunLine(line string) (style.StyleRun, bool) {
	fields := strings.Fields(line)
	if len(fields) < 3 {
		return style.StyleRun{}, false
	}
	// As acme's: a start is digits.
	if fields[0][0] < '0' || fields[0][0] > '9' {
		return style.StyleRun{}, false
	}
	start, err := strconv.Atoi(fields[0])
	if err != nil {
		return style.StyleRun{}, false
	}
	length, err := strconv.Atoi(fields[1])
	if err != nil || length <= 0 {
		return style.StyleRun{}, false
	}
	return style.StyleRun{Name: fields[2], Start: start, End: start + length}, true
}
