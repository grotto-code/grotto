// Keep it clean
package main

import (
	"reflect"
	"testing"
)

// Only verified, unambiguous paths may be trashed
func TestTrashable(t *testing.T) {
	dupes := duplicates([]string{"a.jpg", "Docs/cv.pdf", "Docs/cv.pdf", ""})
	got := trashable([]string{"a.jpg", "Docs/cv.pdf", "Grotto/User/x", "Grotto/git/notes/x", "", "b.txt"}, dupes)

	if want := []string{"a.jpg", "b.txt"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}
