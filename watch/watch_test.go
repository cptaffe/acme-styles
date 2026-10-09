package watch

import (
	"testing"

	"9fans.net/go/acme"
)

// ---- runeByteOffset ----

func TestRuneByteOffset_Empty(t *testing.T) {
	if got := runeByteOffset([]byte{}, 0); got != 0 {
		t.Fatalf("offset 0 in empty slice: want 0, got %d", got)
	}
	if got := runeByteOffset([]byte{}, 5); got != 0 {
		t.Fatalf("offset 5 in empty slice: want 0, got %d", got)
	}
}

func TestRuneByteOffset_ASCII(t *testing.T) {
	b := []byte("hello")
	for i := 0; i <= len(b); i++ {
		if got := runeByteOffset(b, i); got != i {
			t.Errorf("ASCII offset %d: want %d, got %d", i, i, got)
		}
	}
	if got := runeByteOffset(b, 100); got != len(b) {
		t.Errorf("beyond end: want %d, got %d", len(b), got)
	}
}

func TestRuneByteOffset_Multibyte(t *testing.T) {
	b := []byte("日本語")
	cases := []struct{ rune, byte int }{
		{0, 0}, {1, 3}, {2, 6}, {3, 9},
	}
	for _, c := range cases {
		if got := runeByteOffset(b, c.rune); got != c.byte {
			t.Errorf("rune %d → want byte %d, got %d", c.rune, c.byte, got)
		}
	}
}

// ---- Insert ----

func TestInsert_AtStart(t *testing.T) {
	b := []byte("world")
	Insert(&b, 0, []byte("hello "))
	if string(b) != "hello world" {
		t.Fatalf("want %q, got %q", "hello world", b)
	}
}

func TestInsert_AtEnd(t *testing.T) {
	b := []byte("hello")
	Insert(&b, 5, []byte(" world"))
	if string(b) != "hello world" {
		t.Fatalf("want %q, got %q", "hello world", b)
	}
}

func TestInsert_Middle(t *testing.T) {
	b := []byte("helo")
	Insert(&b, 3, []byte("l"))
	if string(b) != "hello" {
		t.Fatalf("want %q, got %q", "hello", b)
	}
}

func TestInsert_Multibyte(t *testing.T) {
	b := []byte("日語")
	Insert(&b, 1, []byte("本"))
	if string(b) != "日本語" {
		t.Fatalf("want %q, got %q", "日本語", b)
	}
}

// ---- Delete ----

func TestDelete_Whole(t *testing.T) {
	b := []byte("hello")
	Delete(&b, 0, 5)
	if string(b) != "" {
		t.Fatalf("want empty, got %q", b)
	}
}

func TestDelete_Prefix(t *testing.T) {
	b := []byte("hello world")
	Delete(&b, 0, 6)
	if string(b) != "world" {
		t.Fatalf("want %q, got %q", "world", b)
	}
}

func TestDelete_Suffix(t *testing.T) {
	b := []byte("hello world")
	Delete(&b, 5, 11)
	if string(b) != "hello" {
		t.Fatalf("want %q, got %q", "hello", b)
	}
}

func TestDelete_Middle(t *testing.T) {
	b := []byte("hello world")
	Delete(&b, 5, 6)
	if string(b) != "helloworld" {
		t.Fatalf("want %q, got %q", "helloworld", b)
	}
}

func TestDelete_Multibyte(t *testing.T) {
	b := []byte("日本語")
	Delete(&b, 1, 2)
	if string(b) != "日語" {
		t.Fatalf("want %q, got %q", "日語", b)
	}
}

func TestDelete_Noop(t *testing.T) {
	b := []byte("hello")
	Delete(&b, 2, 2)
	if string(b) != "hello" {
		t.Fatalf("no-op delete changed body: got %q", b)
	}
}

// ---- Apply ----

func TestApply_NilBody(t *testing.T) {
	var b []byte
	Apply(&b, &acme.WinLogEvent{Op: 'I', Q0: 0, Q1: 5, Nr: 5, Text: []byte("hello")})
	if b != nil {
		t.Fatal("nil body should stay nil after Apply")
	}
}

func TestApply_Insert(t *testing.T) {
	b := []byte("world")
	Apply(&b, &acme.WinLogEvent{Op: 'I', Q0: 0, Q1: 6, Nr: 6, Text: []byte("hello ")})
	if string(b) != "hello world" {
		t.Fatalf("want %q, got %q", "hello world", b)
	}
}

func TestApply_Delete(t *testing.T) {
	b := []byte("hello world")
	Apply(&b, &acme.WinLogEvent{Op: 'D', Q0: 5, Q1: 11})
	if string(b) != "hello" {
		t.Fatalf("want %q, got %q", "hello", b)
	}
}

// ---- round-trip ----

func TestInsertThenDelete(t *testing.T) {
	original := "func main() {}\n"
	b := []byte(original)
	ins := []byte("// comment\n")

	Insert(&b, 0, ins)
	if string(b) != string(ins)+original {
		t.Fatalf("after insert: want %q, got %q", string(ins)+original, b)
	}

	Delete(&b, 0, 11)
	if string(b) != original {
		t.Fatalf("after delete: want %q, got %q", original, b)
	}
}
