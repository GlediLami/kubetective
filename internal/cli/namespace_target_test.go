package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	k8scollect "github.com/GlediLami/kubetective/internal/collect/kubernetes"
	"github.com/GlediLami/kubetective/internal/config"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/pkg/api"
)

func TestNamespaceIsNamedOnce(t *testing.T) {
	for _, raw := range []string{"namespace/shop", "namespace/shop/shop", "ns/shop"} {
		if ref, err := parseResourceRef(raw, "prod"); err != nil || ref.String() != "namespace/shop" || ref.Namespace != "shop" {
			t.Errorf("%s: %+v, %v", raw, ref, err)
		}
	}
	if ref, _ := parseTarget(nil, "shop"); ref.String() != "namespace/shop" {
		t.Errorf("default target %s", ref)
	}

	// Records of older versions name it twice.
	twoClusters(t)
	out, stderr, code := run(t, "investigate", "-n", "prod")
	if code != 0 || strings.Contains(out, "namespace/prod/prod") || !strings.Contains(out, "namespace/prod") {
		t.Errorf("exit %d: %s%s", code, out, stderr)
	}
	files, _ := filepath.Glob(filepath.Join(config.DefaultDir(), "incidents", "*.jsonl"))
	if len(files) != 1 {
		t.Fatalf("records %v", files)
	}
	b, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, files[0], strings.Replace(string(b), `"target":"namespace/prod"`, `"target":"namespace/prod/prod"`, 1))
	if out, stderr, code := run(t, "replay", strings.TrimSuffix(filepath.Base(files[0]), ".jsonl")); code != 0 || strings.Contains(out, "namespace/prod/prod") {
		t.Errorf("replay: exit %d: %s%s", code, out, stderr)
	}
}

// A namespace cannot be rolled back.
func TestAdviceNamesTheWorkload(t *testing.T) {
	c := answerLogs(cluster(nil, healthy("db"), crashing("web")))
	req := &api.InvestigationRequest{Target: model.ResourceRef{Kind: "namespace", Namespace: "prod", Name: "prod"}, Window: api.Since(30 * time.Minute)}
	res, err := newEngine(k8scollect.New(c)).Investigate(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	wantTop(t, res, model.CatCrashLoop, "")
	if do := advice(t, res); !strings.Contains(do, "deployment/prod/web") || strings.Contains(do, "namespace/") {
		t.Errorf("advice %q", do)
	}
}
