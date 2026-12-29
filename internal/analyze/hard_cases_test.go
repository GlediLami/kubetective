package analyze

import (
	"testing"

	"github.com/GlediLami/kubetective/internal/model"
)

var web = model.ResourceRef{Kind: "pod", Namespace: "prod", Name: "web-1"}

func fact(kind string, p map[string]any) model.Observation {
	return model.Observation{ID: kind, Kind: kind, Resource: web, Payload: p}
}

func unhealthy(msg string) model.Observation {
	return fact("event.recorded", map[string]any{"reason": "Unhealthy", "message": msg, "count": 19})
}

func TestUnansweredProbeCalls(t *testing.T) {
	timeout := func(cmd string) string {
		return `Readiness probe failed: command timed out: "` + cmd + `" timed out after 1s`
	}
	for name, tc := range map[string]struct {
		obs  []model.Observation
		want bool
		host string
	}{
		"another service":     {[]model.Observation{unhealthy(timeout("wget -q http://backend:8080/health"))}, true, "backend"},
		"user in the address": {[]model.Observation{unhealthy(timeout("curl http://me:pw@db.example/x"))}, true, "db.example"},
		"redacted":            {[]model.Observation{unhealthy(timeout("wget -q <url>"))}, true, ""},
		"itself":              {[]model.Observation{unhealthy(timeout("wget -q http://localhost:8080/health"))}, false, ""},
		"itself, by IP":       {[]model.Observation{unhealthy(timeout("wget -q http://127.0.0.1/health"))}, false, ""},
		"itself, by IPv6":     {[]model.Observation{unhealthy(timeout("wget -q http://[::1]:80/health"))}, false, ""},
		"no address":          {[]model.Observation{unhealthy(timeout("/bin/check"))}, false, ""},
		"answers with 503":    {[]model.Observation{unhealthy("Readiness probe failed: HTTP probe failed with statuscode: 503")}, false, ""},
		"known dependency": {[]model.Observation{unhealthy(timeout("wget -q http://backend/")),
			fact("dependency.state", map[string]any{"service": "backend", "ready_endpoints": 2})}, false, ""},
		"starved CPU": {[]model.Observation{unhealthy(timeout("wget -q http://backend/")),
			fact("container.spec", map[string]any{"container": "web", "limits": map[string]any{"cpu": "10m"}})}, false, ""},
	} {
		c, ok := UnansweredProbeCalls(tc.obs)[web.String()]
		if ok != tc.want || c.Host != tc.host {
			t.Errorf("%s: found %v, host %q", name, ok, c.Host)
		}
	}
}

func TestExitedAlone(t *testing.T) {
	stop := func(reason string, code int) model.Observation {
		return fact("container.terminated", map[string]any{"reason": reason, "exit_code": code})
	}
	kill := fact("event.recorded", map[string]any{"reason": "Killing", "message": "Container web failed liveness probe, will be restarted"})
	for name, tc := range map[string]struct {
		obs  []model.Observation
		want bool
	}{
		"exit 1":                   {[]model.Observation{stop("Error", 1)}, true},
		"exit 1 after probe kill":  {[]model.Observation{stop("Error", 1), kill}, false},
		"killed by a signal":       {[]model.Observation{stop("Error", 137)}, false},
		"stopped with SIGTERM":     {[]model.Observation{stop("Error", 143)}, false},
		"finished":                 {[]model.Observation{stop("Completed", 0)}, false},
		"out of memory, exit code": {[]model.Observation{stop("OOMKilled", 1)}, false},
	} {
		if _, ok := ExitedAlone(tc.obs)[web.String()]; ok != tc.want {
			t.Errorf("%s: got %v", name, ok)
		}
	}
}
