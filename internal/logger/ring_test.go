package logger

import (
	"reflect"
	"testing"
)

func TestRing(t *testing.T) {
	r := NewRing(3)
	r.Write([]byte("a\n"))
	r.Write([]byte("\x1b[35mb\x1b[0m\nc\n"))
	r.Write([]byte("d\n"))

	if got, want := r.Last(10), []string{"b", "c", "d"}; !reflect.DeepEqual(got, want) {
		t.Errorf("Last(10) = %v, want %v", got, want)
	}
	if got, want := r.Last(2), []string{"c", "d"}; !reflect.DeepEqual(got, want) {
		t.Errorf("Last(2) = %v, want %v", got, want)
	}
}
