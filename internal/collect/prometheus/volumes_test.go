package prometheus

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/GlediLami/kubetective/internal/collect"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/pkg/api"
)

// Volumes are only looked up for the claims that a log about a full disk named.
func TestVolumeUsage(t *testing.T) {
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("query")
		if !strings.Contains(q, "kubelet_volume_stats") {
			fmt.Fprint(w, `{"status":"success","data":{"resultType":"matrix","result":[]}}`)
			return
		}
		asked = append(asked, q)
		v := "[1754582400,\"97\"],[1754582430,\"99.5\"],[1754582460,\"12\"]"
		if strings.Contains(q, "inodes") {
			v = "[1754582400,\"3\"]"
		}
		fmt.Fprintf(w, `{"status":"success","data":{"resultType":"matrix","result":[{"metric":{},"values":[%s]}]}}`, v)
	}))
	defer srv.Close()
	end := time.Date(2026, 8, 7, 14, 0, 0, 0, time.UTC)
	pvc := model.ResourceRef{Kind: "pvc", Namespace: "prod", Name: "data"}
	prior := []model.Observation{{Kind: "pod.state", Resource: model.ResourceRef{Kind: "pod", Namespace: "prod", Name: "a"}}, {Kind: "pvc.state", Resource: pvc}}
	run := func(prior []model.Observation) []model.Observation {
		obs, _, err := New(srv.URL).Collect(context.Background(), &collect.ScopePlan{Prior: prior, Window: api.Window{Start: end.Add(-time.Hour), End: end}})
		if err != nil {
			t.Fatal(err)
		}
		return obs
	}
	if obs := run(prior); len(obs) != 0 || len(asked) != 0 {
		t.Errorf("asked %v without a reason", asked)
	}
	obs := run(append(prior, model.Observation{Kind: "claim.storage", Resource: pvc}))
	if len(obs) != 1 || obs[0].Kind != "volume.usage" || obs[0].Resource != pvc || obs[0].Payload["used_percent"] != 99.5 || obs[0].Payload["inodes_percent"] != 3.0 {
		t.Errorf("got %+v", obs)
	}
	if len(asked) != 2 || asked[0] != `100 * max(kubelet_volume_stats_used_bytes{namespace="prod", persistentvolumeclaim="data"}) / max(kubelet_volume_stats_capacity_bytes{namespace="prod", persistentvolumeclaim="data"})` {
		t.Errorf("asked %q", asked)
	}
}
