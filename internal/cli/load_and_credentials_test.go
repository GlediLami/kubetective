package cli

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"

	k8scollect "github.com/GlediLami/kubetective/internal/collect/kubernetes"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/scan"
)

// Each of the twenty investigations of a scan needs the Services.
func TestScanAsksOnceForAListThatFails(t *testing.T) {
	var ws []workload
	for _, n := range strings.Split("abcdefghijklmnopqrst", "") {
		ws = append(ws, crashing("w"+n))
	}
	c, calls := cluster([]runtime.Object{node(corev1.ConditionTrue)}, ws...), 0
	c.PrependReactor("list", "services", func(k8stesting.Action) (bool, runtime.Object, error) {
		calls++
		return true, nil, apierrors.NewGenericServerResponse(http.StatusGatewayTimeout, "list", corev1.Resource("services"), "", "timeout", 0, true)
	})
	res, err := scan.Run(context.Background(), c, newEngine(k8scollect.New(answerLogs(c))), scan.Options{Now: testNow})
	if err != nil {
		t.Fatal(err)
	}
	if calls > 2 { // the scan itself, and once for the investigations
		t.Errorf("%d calls", calls)
	}
	if !strings.Contains(strings.Join(res.Unchecked, " "), "services") {
		t.Errorf("the scan does not say that the Services are missing: %v", res.Unchecked)
	}
}

func TestTokenInAMessageIsInNoFact(t *testing.T) {
	const token = "ghp_SuperSecretToken1234"
	u := ks("apps", "", condAgo("Ready", "False", "BuildFailed", "accumulating resources: failed to run 'git fetch https://deploy:"+token+"@git.example.com/x.git'", 3*time.Hour))
	res := investigateUpdate(t, model.ResourceRef{Kind: "kustomization", Namespace: "flux-system", Name: "apps"}, u)
	all := mustJSON(t, res)
	if strings.Contains(all, token) || !strings.Contains(all, "@git.example.com/x.git") {
		t.Errorf("got %s", all)
	}
}
