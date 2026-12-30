package analyze

import (
	"testing"

	"github.com/GlediLami/kubetective/internal/model"
)

func TestErrorLine(t *testing.T) {
	for _, c := range []struct {
		name  string
		lines []any
		want  string
		ok    bool
	}{
		{"go panic before the stack", []any{"starting", "panic: runtime error: index out of range", "goroutine 1 [running]:", "exit status 2: failed"}, "panic: runtime error: index out of range", true},
		{"python traceback", []any{"Traceback (most recent call last):", `  File "a.py", line 1`, "KeyError: 'DB_HOST'"}, "KeyError: 'DB_HOST'", true},
		{"java cause", []any{"Exception in thread main", "Caused by: java.net.ConnectException: Connection refused", "\tat x.y.z(A.java:1)"}, "Caused by: java.net.ConnectException: Connection refused", true},
		{"no errors is not an error", []any{"compiled with 0 errors", `level=info msg="failover ready" err=nil`}, "", false},
		{"secrets are removed", []any{"fatal: password=hunter2 was refused by 10.1.2.3:5432"}, "fatal: password=<redacted> was refused by <ip>", true},
		{"nothing", nil, "", false},
	} {
		got, ok := ErrorLine(model.Observation{Payload: map[string]any{"lines": c.lines}})
		if got != c.want || ok != c.ok {
			t.Errorf("%s: %q %v, want %q", c.name, got, ok, c.want)
		}
	}
}

func TestShortRevision(t *testing.T) {
	for in, want := range map[string]string{
		"5cdf5240a400fac07b15062daa9ed1ea17f6cfc2":           "5cdf5240",
		"main@sha1:5cdf5240a400fac07b15062daa9ed1ea17f6cfc2": "main@sha1:5cdf5240",
		"0.1.0+201392d80016":                                 "0.1.0+201392d80016",
		"v1.2.3":                                             "v1.2.3",
	} {
		if got := ShortRevision(in); got != want {
			t.Errorf("%s: %s", in, got)
		}
	}
}
