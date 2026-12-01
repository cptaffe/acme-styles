package watch

import (
	"bytes"
	"slices"
	"sort"
	"unicode/utf8"
)

// Document is a window's body as its events have built it, the seq it is at,
// and an index of its lines, so that offsets in runes, bytes and rows convert
// by a search and a scan of one line rather than a scan of the body.
//
// A Document is for one goroutine, the one reading the window's events.
type Document struct {
	Body []byte
	Seq  int

	// lines holds the first byte and rune of each line, in order.
	lines []lineStart
}

type lineStart struct{ b, r int }

// Update applies ev to d if it is a Get or an edit, and reports whether it
// was.
func (d *Document) Update(ev Event) bool {
	switch e := ev.(type) {
	case GetEvent:
		d.Body, d.Seq = e.Body, e.Seq
		d.index()
	case EditEvent:
		if d.Body == nil {
			return true
		}
		switch e.Edit.Op {
		case 'I':
			d.insert(e.Edit.Q0, e.Edit.Text)
		case 'D':
			d.delete(e.Edit.Q0, e.Edit.Q1)
		}
		d.Seq = e.Seq
	default:
		return false
	}
	return true
}

// ByteOffset returns the byte offset of rune q, or len(Body) past the end.
func (d *Document) ByteOffset(q int) int {
	i := sort.Search(len(d.lines), func(i int) bool { return d.lines[i].r > q }) - 1
	if i < 0 {
		return 0
	}
	b, r := d.lines[i].b, d.lines[i].r
	for r < q && b < len(d.Body) {
		_, size := utf8.DecodeRune(d.Body[b:])
		b += size
		r++
	}
	return b
}

// RuneOffset returns the rune offset of byte b, which must start a rune.
func (d *Document) RuneOffset(b int) int {
	i := d.line(b)
	if i < 0 {
		return 0
	}
	return d.lines[i].r + utf8.RuneCount(d.Body[d.lines[i].b:b])
}

// Point returns the row of byte b and its column in bytes, as tree-sitter
// counts them.
func (d *Document) Point(b int) (row, col int) {
	i := d.line(b)
	if i < 0 {
		return 0, b
	}
	return i, b - d.lines[i].b
}

// line returns the index of the line holding byte b.
func (d *Document) line(b int) int {
	return sort.Search(len(d.lines), func(i int) bool { return d.lines[i].b > b }) - 1
}

// index builds lines from Body.
func (d *Document) index() {
	d.lines = d.lines[:0]
	if d.Body == nil {
		return
	}
	d.lines = append(d.lines, lineStart{})
	d.lines = appendLines(d.lines, d.Body, 0, 0)
}

// appendLines appends the start of each line that begins after a newline in
// text, which starts at byte b and rune r.
func appendLines(lines []lineStart, text []byte, b, r int) []lineStart {
	for {
		i := bytes.IndexByte(text, '\n')
		if i < 0 {
			return lines
		}
		r += utf8.RuneCount(text[:i+1])
		b += i + 1
		lines = append(lines, lineStart{b, r})
		text = text[i+1:]
	}
}

// insert splices text into Body at rune q, in place, and indexes it.
func (d *Document) insert(q int, text []byte) {
	off := d.ByteOffset(q)
	n := utf8.RuneCount(text)
	i := d.line(off) + 1 // lines from i start after the insertion
	for j := i; j < len(d.lines); j++ {
		d.lines[j].b += len(text)
		d.lines[j].r += n
	}
	d.lines = slices.Insert(d.lines, i, appendLines(nil, text, off, q)...)
	d.Body = slices.Insert(d.Body, off, text...)
}

// delete removes runes [q0, q1) from Body, in place, and from the index.
func (d *Document) delete(q0, q1 int) {
	off0, off1 := d.ByteOffset(q0), d.ByteOffset(q1)
	if off1 <= off0 {
		return
	}
	// Lines starting in (off0, off1] began after a deleted newline.
	i := d.line(off0) + 1
	j := i
	for j < len(d.lines) && d.lines[j].b <= off1 {
		j++
	}
	for k := j; k < len(d.lines); k++ {
		d.lines[k].b -= off1 - off0
		d.lines[k].r -= q1 - q0
	}
	d.lines = slices.Delete(d.lines, i, j)
	d.Body = slices.Delete(d.Body, off0, off1)
}
