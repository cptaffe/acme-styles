package server

import (
	"reflect"
	"testing"

	"github.com/cptaffe/acme-styles/style"
)

func TestInsertSpans(t *testing.T) {
	runs := []style.StyleRun{{Name: "a", Start: 0, End: 4}, {Name: "b", Start: 4, End: 8}}
	got := insertSpans(runs, 2, 3)
	want := []style.StyleRun{{Name: "a", Start: 0, End: 2}, {Name: "a", Start: 5, End: 7}, {Name: "b", Start: 7, End: 11}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("insertSpans = %v, want %v", got, want)
	}
}

func TestParseSpans(t *testing.T) {
	got := ParseSpans("0 3 keyword\n-1 4 string\n:comment fg=000000\n5 0 x\n7 2 number\n")
	want := []style.StyleRun{{Name: "keyword", Start: 0, End: 3}, {Name: "number", Start: 7, End: 9}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ParseSpans = %v, want %v", got, want)
	}
}

func TestComposeDefined(t *testing.T) {
	layers := []*Layer{
		{ID: 1, Name: "lsp", Runs: []style.StyleRun{{Name: "namespace", Start: 0, End: 5}}},
		{ID: 2, Name: "treesitter", Runs: []style.StyleRun{{Name: "string", Start: 0, End: 5}}},
	}
	order := []string{"lsp", "treesitter"}
	got := compose(order, layers, definedNames([]byte("tag\tbg=ffffff\nstring\tfg=880000\n")))
	want := []style.StyleRun{{Name: "string", Start: 0, End: 5}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("compose = %v, want %v", got, want)
	}
	got = compose(order, layers, nil)
	want = []style.StyleRun{{Name: "namespace", Start: 0, End: 5}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("compose, all defined = %v, want %v", got, want)
	}
}
