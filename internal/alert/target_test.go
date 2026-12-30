package alert

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// Whoever can raise an alert chooses its labels. A value that no Kubernetes
// object can have as its name is not a target.
func TestTargetNamesAreChecked(t *testing.T) {
	for name, c := range map[string]struct {
		labels map[string]string
		want   string // empty when there is no target
	}{
		"plain":               {map[string]string{"namespace": "prod", "deployment": "web.v2-a"}, "deployment/prod/web.v2-a"},
		"escape sequence":     {map[string]string{"namespace": "prod", "deployment": "x\x1b[2J"}, "namespace/prod/prod"},
		"the next label":      {map[string]string{"namespace": "prod", "pod": "a b", "statefulset": "db"}, "statefulset/prod/db"},
		"new line":            {map[string]string{"pod": "x\nCause: fine"}, ""},
		"right to left":       {map[string]string{"pod": "x\u202ey"}, ""},
		"slash":               {map[string]string{"pod": "../x"}, ""},
		"too long":            {map[string]string{"pod": strings.Repeat("a", 300)}, ""},
		"namespace alone":     {map[string]string{"namespace": "p\x1b[31m"}, ""},
		"never another space": {map[string]string{"namespace": "p\x1b[31m", "deployment": "web"}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			body, _ := json.Marshal(map[string]any{"alerts": []any{map[string]any{"status": "firing", "labels": c.labels}}})
			for _, kind := range []Kind{Alertmanager, Grafana} {
				p, err := Parse(kind, body)
				if c.want == "" {
					if !errors.Is(err, ErrNoTarget) {
						t.Errorf("%s: %+v, %v", kind, p, err)
					}
					continue
				}
				if err != nil || p.Target.String() != c.want {
					t.Errorf("%s: %+v, %v", kind, p, err)
				}
			}
		})
	}
}
