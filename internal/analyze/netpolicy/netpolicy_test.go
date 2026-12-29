package netpolicy

import (
	"context"
	"strings"
	"testing"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/model"
)

func TestAnalyze(t *testing.T) {
	pod := model.ResourceRef{Kind: "pod", Namespace: "prod", Name: "web-1"}
	ob := func(kind string, p map[string]any) model.Observation {
		return model.Observation{ID: kind, Kind: kind, Resource: pod, Payload: p}
	}
	crash := ob("container.waiting", map[string]any{"reason": "CrashLoopBackOff", "last_exit_code": 1})
	log := func(l string) model.Observation {
		return ob("log.snippet", map[string]any{"lines": []any{l}, "line_count": 1})
	}
	dep := func(via string) model.Observation {
		return ob("dependency.state", map[string]any{"service": "db", "via_kind": via, "via": via + " x", "blocked_by": []any{"locked"}, "blocked_direction": "ingress"})
	}
	dns := ob("network.dns", map[string]any{"blocked_by": []any{"egress"}})
	score := func(obs ...model.Observation) (string, float64) {
		_, hs, _, err := New().Analyze(context.Background(), &analyze.AnalysisInput{Observations: obs})
		if err != nil {
			t.Fatal(err)
		}
		if len(hs) == 0 {
			return "", 0
		}
		return hs[0].Claim, hs[0].Score.Margin
	}
	if c, _ := score(dep("env")); c != "" {
		t.Errorf("a healthy pod: %s", c)
	}
	c, timeout := score(crash, dep("env"), log("error: dial db:6379: i/o timeout"))
	if !strings.Contains(c, "NetworkPolicy locked blocks the connection to service db") {
		t.Error(c)
	}
	_, silent := score(crash, dep("env"))
	_, refused := score(crash, dep("env"), log("error: connection refused"))
	_, waits := score(crash, dep("init"))
	if !(timeout > silent && silent > refused && waits > silent) {
		t.Errorf("timeout %v, waits %v, silent %v, refused %v", timeout, waits, silent, refused)
	}
	if c, _ := score(crash, dns, log("nc: bad address 'db'")); !strings.Contains(c, "cluster DNS") {
		t.Error(c)
	}
	// Both are blocked, and the log decides.
	if c, _ := score(crash, dns, dep("env"), log("error: could not resolve db")); !strings.Contains(c, "cluster DNS") {
		t.Error(c)
	}
}
