package who

import (
	"strings"
	"testing"
)

func TestTwoHalvesAreNeverEqual(t *testing.T) {
	long := "The drain of node a cannot finish: " + strings.Repeat("x", 80)
	for name, c := range map[string]struct{ a, b, one, other string }{
		"two causes":        {"Node a is under pressure (DiskPressure)", "Image x is missing: 404", "Node a is under pressure", "Image x is missing"},
		"two drains":        {"The drain of node a cannot finish: PodDisruptionBudget one allows no eviction (minAvailable 1)", "The drain of node a cannot finish: the PodDisruptionBudgets b and c select the same pods of deployment/x/y, and more", "PodDisruptionBudget one allows no eviction", "the PodDisruptionBudgets b and c select the same pods of"},
		"differ at the end": {long + "1", long + "2", "xxx", "xxx"},
	} {
		one, other := apart(c.a, c.b)
		if one == other || !strings.HasPrefix(one, c.one) || !strings.HasPrefix(other, c.other) {
			t.Errorf("%s: %q and %q", name, one, other)
		}
	}
	if one, other := apart("The same: a", "The same: a"); one != other {
		t.Errorf("%q and %q", one, other) // settle then names neither
	}
}
