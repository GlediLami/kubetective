package who

import (
	"testing"

	"github.com/GlediLami/kubetective/internal/model"
)

func TestTwoBudgets(t *testing.T) {
	for ns, want := range map[string]model.Side{"prod": model.SideWorkload, "kube-system": model.SideUnclear} {
		v := &view{labels: map[string]string{"several": ""}, at: model.ResourceRef{Kind: "deployment", Namespace: ns, Name: "dns"}}
		if got := drain(v).side; got != want {
			t.Errorf("%s: %s", ns, got)
		}
	}
}
