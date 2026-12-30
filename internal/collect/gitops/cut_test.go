package gitops

import (
	"strings"
	"testing"
)

// A user without a password looks like a host when the text ends inside of it.
func TestNoTokenInAMessageThatIsCut(t *testing.T) {
	msg := "failed to list refs: Get " + strings.Repeat("x", 100) + " https://abcdefgh12345678abcdefgh12345678@git.example.com/shop.git: 403"
	if got := truncate(msg, 160); strings.Contains(got, "abcdefgh") || !strings.Contains(got, "https://<redacted>@git") {
		t.Errorf("got %s", got)
	}
}
