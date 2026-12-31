package analyze

import (
	"testing"
	"time"
)

func TestAgeNeverSaysZeroMinutes(t *testing.T) {
	for d, want := range map[time.Duration]string{
		-time.Second: "less than a minute", 0: "less than a minute", 59 * time.Second: "less than a minute",
		time.Minute: "1 minute", 119 * time.Second: "1 minute", 2 * time.Minute: "2 minutes", 90 * time.Minute: "90 minutes",
	} {
		if got := Age(d); got != want {
			t.Errorf("Age(%s) = %q, want %q", d, got, want)
		}
	}
}
