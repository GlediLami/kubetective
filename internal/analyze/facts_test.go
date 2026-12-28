package analyze

import (
	"testing"

	"github.com/GlediLami/kubetective/internal/model"
)

func obs(kind string, p map[string]any) model.Observation {
	return model.Observation{Kind: kind, Resource: model.ResourceRef{Kind: "pod", Namespace: "prod", Name: "web"}, Payload: p}
}

func throttling(limit string, metrics ...float64) []model.Observation {
	out := []model.Observation{
		obs("container.spec", map[string]any{"container": "app", "limits": map[string]any{"cpu": limit}}),
		obs("event.recorded", map[string]any{"reason": "Unhealthy", "message": "Liveness probe failed: context deadline exceeded", "count": 4.0}),
	}
	if len(metrics) == 2 {
		out = append(out,
			obs("metric.series", map[string]any{"metric": "container_cpu_cfs_throttled_periods_total", "container": "app", "first": 0.0, "last": metrics[0]}),
			obs("metric.series", map[string]any{"metric": "container_cpu_cfs_periods_total", "container": "app", "first": 0.0, "last": metrics[1]}))
	}
	return out
}

func TestCPUStarved(t *testing.T) {
	for _, tc := range []struct {
		name string
		obs  []model.Observation
		want bool
	}{
		{"tiny limit, no metric", throttling("10m"), true},
		{"normal limit, no metric", throttling("500m"), false},
		{"normal limit, throttled", throttling("500m", 60, 100), true},
		{"tiny limit, measured fine", throttling("10m", 2, 100), false},
		{"no timeouts", throttling("10m")[:1], false},
	} {
		s, got := CPUStarved(tc.obs)["pod/prod/web"]
		if got != tc.want {
			t.Errorf("%s: starved = %v, want %v", tc.name, got, tc.want)
		}
		if got && s.Timeouts != 4 {
			t.Errorf("%s: timeouts = %d, want the event count 4", tc.name, s.Timeouts)
		}
	}
}
