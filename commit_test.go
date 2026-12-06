package main

import (
	"reflect"
	"testing"
)

func TestPendingFiles(t *testing.T) {
	logs := `{"level":"notice","msg":"Skipped copy as --dry-run is set (size 3)","object":"b/new.txt"}
{"level":"notice","msg":"Skipped copy as --dry-run is set (size 9)","object":"a.pdf"}
{"level":"notice","msg":"There was nothing to transfer"}
not json`
	if got, want := pendingFiles(logs), []string{"a.pdf", "b/new.txt"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}
