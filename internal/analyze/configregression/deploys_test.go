package configregression

import (
	"testing"
	"time"

	"github.com/GlediLami/kubetective/internal/model"
)

func deploysAt(list ...string) []deploy { // started, ended, revision
	var out []any
	for i := 0; i < len(list); i += 3 {
		out = append(out, map[string]any{"started": "2026-12-30T" + list[i] + "Z", "finished": "2026-12-30T" + list[i+1] + "Z", "revision": list[i+2]})
	}
	return deploysOf(model.Observation{Payload: map[string]any{"deploys": out}}, time.Time{})
}

// The times of the first case are from a real cluster.
func TestDeployThatMadeAVersion(t *testing.T) {
	for name, c := range map[string]struct {
		deploys []deploy
		want    string
	}{
		"another sync 50 s later":   {deploysAt("13:48:07", "13:48:07", "later", "13:47:16", "13:47:17", "right", "13:45:55", "13:45:56", "older"), "right"},
		"any order":                 {deploysAt("13:45:55", "13:45:56", "older", "13:47:16", "13:47:17", "right", "13:48:07", "13:48:07", "later"), "right"},
		"the controller needs 2 s":  {deploysAt("13:47:14", "13:47:15", "right"), "right"},
		"ended before":              {deploysAt("13:47:01", "13:47:02", "good"), "?"}, // the bad one was not on record
		"two in the same second":    {deploysAt("13:47:16", "13:47:17", "one", "13:47:16", "13:47:18", "two"), "?"},
		"the clocks differ":         {deploysAt("13:47:40", "13:47:41", "later"), "?"},
		"only long before":          {deploysAt("13:40:00", "13:41:00", "older"), ""},
		"only long after":           {deploysAt("13:49:00", "13:49:10", "later"), ""},
		"the revision is not known": {deploysAt("13:47:16", "13:47:17", ""), "?"},
	} {
		got := ""
		if d := madeDuring(c.deploys, time.Date(2026, 12, 30, 13, 47, 17, 0, time.UTC)); d != nil {
			if got = d.revision; got == "" {
				got = "?"
			}
		}
		if got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

func TestDeployBetweenTwoRuns(t *testing.T) {
	from, to := time.Date(2026, 12, 30, 13, 0, 0, 0, time.UTC), time.Date(2026, 12, 30, 14, 0, 0, 0, time.UTC)
	if d := between(deploysAt("13:10:00", "13:10:01", "a", "12:10:00", "12:10:01", "b"), from, to); d == nil || d.revision != "a" {
		t.Errorf("one: %+v", d)
	}
	if d := between(deploysAt("13:10:00", "13:10:01", "a", "13:20:00", "13:20:01", "b"), from, to); d == nil || d.revision != "" {
		t.Errorf("two: %+v", d)
	}
	if d := between(deploysAt("12:10:00", "12:10:01", "b"), from, to); d != nil {
		t.Errorf("none: %+v", d)
	}
}
