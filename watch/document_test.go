package watch

import (
	"bytes"
	"math/rand"
	"testing"
	"unicode/utf8"

	"9fans.net/go/acme"
)

// TestDocumentIndex applies random edits and checks after each that the body
// is what splicing gives and that every offset converts as a scan of the
// whole body would.
func TestDocumentIndex(t *testing.T) {
	pieces := []string{"a", "é", "世界", "\n", "\n\n", "x\ny", "ab\n", ""}
	for seed := range int64(300) {
		r := rand.New(rand.NewSource(seed))
		var d Document
		d.Update(GetEvent{Body: []byte("héllo\nwörld\n\nend"), Seq: 0})
		want := []rune(string(d.Body))
		for step := range 40 {
			n := len(want)
			if r.Intn(2) == 0 || n == 0 {
				q := r.Intn(n + 1)
				text := pieces[r.Intn(len(pieces))]
				if text == "" {
					continue
				}
				nr := utf8.RuneCountInString(text)
				d.Update(EditEvent{Edit: &acme.WinLogEvent{Op: 'I', Q0: q, Q1: q + nr, Nr: nr, Text: []byte(text)}, Seq: step + 1})
				want = append(want[:q:q], append([]rune(text), want[q:]...)...)
			} else {
				q0 := r.Intn(n)
				q1 := q0 + 1 + r.Intn(min(5, n-q0))
				d.Update(EditEvent{Edit: &acme.WinLogEvent{Op: 'D', Q0: q0, Q1: q1}, Seq: step + 1})
				want = append(want[:q0:q0], want[q1:]...)
			}
			if string(d.Body) != string(want) {
				t.Fatalf("seed %d step %d: body %q, want %q", seed, step, d.Body, string(want))
			}
			if d.Seq != step+1 {
				t.Fatalf("seed %d step %d: seq %d", seed, step, d.Seq)
			}
			checkOffsets(t, &d)
		}
	}
}

func checkOffsets(t *testing.T, d *Document) {
	t.Helper()
	b := 0
	for q := 0; ; q++ {
		if got := d.ByteOffset(q); got != b {
			t.Fatalf("ByteOffset(%d) = %d, want %d in %q", q, got, b, d.Body)
		}
		if got := d.RuneOffset(b); got != q {
			t.Fatalf("RuneOffset(%d) = %d, want %d in %q", b, got, q, d.Body)
		}
		row := bytes.Count(d.Body[:b], []byte("\n"))
		col := b - (bytes.LastIndexByte(d.Body[:b], '\n') + 1)
		if gr, gc := d.Point(b); gr != row || gc != col {
			t.Fatalf("Point(%d) = %d,%d, want %d,%d in %q", b, gr, gc, row, col, d.Body)
		}
		if b == len(d.Body) {
			break
		}
		_, size := utf8.DecodeRune(d.Body[b:])
		b += size
	}
	if got := d.ByteOffset(len([]rune(string(d.Body))) + 3); got != len(d.Body) {
		t.Fatalf("ByteOffset past the end = %d, want %d", got, len(d.Body))
	}
}
