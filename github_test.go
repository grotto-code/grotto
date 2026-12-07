package main

import (
	"bufio"
	"strings"
	"testing"
)

func TestGitHubURL(t *testing.T) {
	if got := repoURL("github:me/repo"); got != "gcrypt::https://github.com/me/repo.git" {
		t.Fatalf("repoURL = %s", got)
	}
}

// anything but y, then the exact name, keeps the Drive copy without touching rclone
func TestOfferDriveTrashKeeps(t *testing.T) {
	for _, in := range []string{"\n", "n\n", "y\nwrong\n"} {
		var out strings.Builder
		if err := offerDriveTrash("gdrive:Grotto/git", "repo", bufio.NewReader(strings.NewReader(in)), &out); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), "kept the Drive copy") {
			t.Fatalf("input %q: %s", in, out.String())
		}
	}
}

// a forced push prefixes every refspec, since the helper refuses non fast-forward updates otherwise
func TestPushArgsForce(t *testing.T) {
	for _, a := range pushArgs([]string{"main"}, true)[2:] {
		if !strings.HasPrefix(a, "+") {
			t.Fatalf("refspec %s is not forced", a)
		}
	}
	if got := pushArgs([]string{"main"}, false)[2]; got != "main" {
		t.Fatalf("plain push changed the refspec to %s", got)
	}
}
