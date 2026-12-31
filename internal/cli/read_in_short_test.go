package cli

import (
	"strings"
	"testing"
	"time"

	"github.com/GlediLami/kubetective/internal/report"
)

// A limit of this tool is no read that failed, and it says how many pods it is about.
func TestHowManyFailedPodsWereReadInShort(t *testing.T) {
	for n, want := range map[int]string{4: "", 87: "83 of 87 failed pods in full"} {
		res := diagnoseMany(t, loses(1, evictedAt(ownLimit, every(10*time.Second, time.Minute, n)...)...), "deployment")
		got := report.NotSeen(res)
		if want != "" && !strings.Contains(got, want) || want == "" && strings.Contains(got, "failed pods") || strings.Contains(got, "(failed)") {
			t.Errorf("%d pods: %q", n, got)
		}
	}
}
