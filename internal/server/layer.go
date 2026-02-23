package server

import "github.com/cptaffe/acme-styles/style"

// Layer is a named collection of palette entries and style runs.
//
// hasAddr/addrQ0/addrQ1 mirror acme's w->hasaddr and w->addr: they are set
// when the layer's addr file is written, cleared when addr is opened
// (nopen 0→1 reset) or consumed at style-open time.
//
// seqArmed/seqCheck implement the seq-guard mechanism: when a client writes
// a seq value to the layer's seq file, seqArmed is set and seqCheck records
// that value.  The first write to the style file then calls ConsumeSeqCheck,
// which verifies ws.seq == seqCheck and clears the guard.  If the window
// received any I/D events between arming and the style write, ws.seq will
// have advanced and the write is rejected with "seq mismatch".
type Layer struct {
	ID      int
	Name    string
	Palette []style.PaletteEntry
	Runs    []style.StyleRun

	hasAddr bool
	addrQ0  int
	addrQ1  int

	seqArmed bool
	seqCheck int
}
