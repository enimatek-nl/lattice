package api

import (
	"reflect"
	"testing"
)

// TestSplitList covers the query-parameter reader behind `?membership=` and
// `?filter=`. The parts a client means are the non-empty ones, and the blank it
// may wrap around them is any blank a query string can carry — a form or a proxy
// that folds a line puts a carriage return in a value as happily as a space.
func TestSplitList(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want []string
	}{
		{"one value is one part", "join", []string{"join"}},
		{"a list keeps its order", "join,invite,leave", []string{"join", "invite", "leave"}},
		{"spaces around a part are not the part", " join , invite ", []string{"join", "invite"}},
		{"tabs and newlines go the same way", "\tjoin\n,\tinvite\r\n", []string{"join", "invite"}},
		{"an empty list is no filter", "", nil},
		{"commas alone ask for nothing", " , , ", nil},
		{"a trailing comma is not an empty part", "join,", []string{"join"}},
		{"a leading comma is not an empty part", ",join", []string{"join"}},
		{"a hole in the list closes", "join,,leave", []string{"join", "leave"}},
		{"no comma means no split", "m.room.message", []string{"m.room.message"}},
		{"a comma inside a value still splits it", "m.room.message,m.room.topic", []string{"m.room.message", "m.room.topic"}},
		{"a value that is only a comma", ",", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := splitList(tt.in); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("splitList(%q) = %#v, want %#v", tt.in, got, tt.want)
			}
		})
	}
}
