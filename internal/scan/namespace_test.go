package scan

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/pkg/api"
)

func refuse(c interface {
	PrependReactor(verb, resource string, r k8stesting.ReactionFunc)
}, no func(resource, ns string) bool) {
	c.PrependReactor("*", "*", func(a k8stesting.Action) (bool, runtime.Object, error) {
		r := a.GetResource()
		if r.Resource == "resource" || !no(r.Resource, a.GetNamespace()) {
			return false, nil, nil
		}
		return true, nil, apierrors.NewForbidden(r.GroupResource(), "", nil)
	})
}

func onlyIn(ns string) func(string, string) bool {
	return func(_, in string) bool { return in != ns }
}

func TestScanFallsBackToOneNamespace(t *testing.T) {
	hidden := pod("b", crashing)
	hidden.Namespace = "other"
	c := fake.NewClientset(pod("a", of("web"), crashing), hidden)
	refuse(c, onlyIn("prod"))
	res, err := Run(context.Background(), c, &verdicts{}, Options{Now: now, Fallback: "prod"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Items) != 1 || res.Namespace != "prod" || !strings.Contains(res.Notice, "only namespace prod was scanned") {
		t.Errorf("result = %+v", res)
	}
	b, _ := json.Marshal(res)
	for _, k := range []string{`"namespace":"prod"`, `"notice":"only namespace prod`, `"not_covered":["Flux"`} {
		if !strings.Contains(string(b), k) {
			t.Errorf("%s is missing in %s", k, b)
		}
	}
	var text, md bytes.Buffer
	res.Text(&text)
	res.Markdown(&md, func(s string) string { return s })
	if !strings.HasPrefix(text.String(), "only namespace prod was scanned") || !strings.HasPrefix(md.String(), "**only namespace prod was scanned") {
		t.Errorf("text = %s\nmarkdown = %s", &text, &md)
	}

	// With the right to read all namespaces nothing is narrowed.
	res, err = Run(context.Background(), fake.NewClientset(pod("a"), hidden), &verdicts{}, Options{Now: now, Fallback: "prod"})
	if err != nil || res.Notice != "" || res.Namespace != "" || res.PodsScanned != 2 {
		t.Errorf("result = %+v, %v", res, err)
	}
}

func TestRefusedScanSaysWhatToDo(t *testing.T) {
	for name, tc := range map[string]struct {
		opt  Options
		want []string
	}{
		"all wanted":       {Options{}, []string{"may not list pods in all namespaces", "-n <namespace>", "deploy/rbac.yaml"}},
		"fallback refused": {Options{Fallback: "team"}, []string{"not in namespace team either", "-n <namespace>", "doctor"}},
		"named":            {Options{Namespace: "team", Fallback: "prod"}, []string{"may not list pods in namespace team", "doctor -n team"}},
	} {
		c := fake.NewClientset(pod("a"))
		refuse(c, onlyIn("prod"))
		tc.opt.Now = now
		_, err := Run(context.Background(), c, &verdicts{}, tc.opt)
		if !apierrors.IsForbidden(err) {
			t.Errorf("%s: %v", name, err)
			continue
		}
		for _, w := range tc.want {
			if !strings.Contains(err.Error(), w) {
				t.Errorf("%s: %q is missing in %v", name, w, err)
			}
		}
	}
	if _, err := Run(context.Background(), fake.NewClientset(pod("a")), &verdicts{}, Options{Now: now, Namespace: "prdo"}); err == nil || err.Error() != "namespace prdo does not exist" {
		t.Errorf("typo in the namespace: %v", err)
	}
	empty := fake.NewClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "new"}})
	if _, err := Run(context.Background(), empty, &verdicts{}, Options{Now: now, Namespace: "new"}); err != nil {
		t.Errorf("empty namespace: %v", err)
	}
}

// A clean result says in the next line what it does not cover.
func TestCleanScanNamesItsLimits(t *testing.T) {
	c := fake.NewClientset(pod("a"))
	refuse(c, func(r, _ string) bool { return r == "jobs" })
	path := filepath.Join(t.TempDir(), "seen.json")
	st, err := LoadState(path)
	if err != nil {
		t.Fatal(err)
	}
	res, err := Run(context.Background(), c, &verdicts{}, Options{Now: now, State: st, Dynamic: dynfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), routeLists)})
	if err != nil {
		t.Fatal(err)
	}
	var text bytes.Buffer
	res.Text(&text)
	want := "nothing is broken (1 pods checked)\nnot checked, because they could not be read: jobs\na scan never checks: " + strings.Join(NotCovered, ", ") + "\n"
	if text.String() != want {
		t.Errorf("got  %q\nwant %q", &text, want)
	}
}

// blinkered investigates without the right to read Argo CD and Flux, which the
// list of what a scan never checks names already, without the right to read nodes, and events time out.
type blinkered struct{ verdicts }

func (b *blinkered) Investigate(ctx context.Context, req *api.InvestigationRequest) (*api.InvestigationResult, error) {
	res, err := b.verdicts.Investigate(ctx, req)
	if err == nil {
		res.EvidenceGaps = append(res.EvidenceGaps, model.EvidenceGap{Category: model.GapPermission, Expected: "nodes"}, model.EvidenceGap{Category: model.GapReadFailed, Expected: "events"}, model.EvidenceGap{Category: model.GapPermission, Expected: "applications.argoproj.io in argocd"},
			model.EvidenceGap{Category: model.GapReadFailed, Expected: "helmreleases.helm.toolkit.fluxcd.io in flux-system, prod"}, model.EvidenceGap{Category: "collector-down", Expected: "metrics"})
	}
	return res, err
}

func TestScanCollectsTheGapsOfItsInvestigations(t *testing.T) {
	res, err := Run(context.Background(), fake.NewClientset(pod("a", crashing), pod("b", crashing)), &blinkered{}, Options{Now: now})
	if err != nil || !slices.Equal(res.Unchecked, []string{"nodes", "events"}) {
		t.Errorf("unchecked = %v, %v", res.Unchecked, err)
	}
}

// A refusal for a kind that the cluster does not have is no gap.
func TestRefusedKindThatDoesNotExist(t *testing.T) {
	gw := schema.GroupVersion{Group: "gateway.networking.k8s.io", Version: "v1"}
	for _, installed := range []bool{false, true} {
		c := fake.NewClientset(pod("a"))
		if installed {
			c.Resources = []*metav1.APIResourceList{{GroupVersion: gw.String(), APIResources: []metav1.APIResource{{Name: "gateways"}, {Name: "httproutes"}}}}
		}
		d := dynfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
			gw.WithResource("gateways"): "GatewayList", gw.WithResource("httproutes"): "HTTPRouteList",
			{Group: "cert-manager.io", Version: "v1", Resource: "certificates"}: "CertificateList"})
		refuse(d, func(string, string) bool { return true })
		res, err := Run(context.Background(), c, &verdicts{}, Options{Now: now, Dynamic: d})
		if err != nil {
			t.Fatal(err)
		}
		if want := installed; slices.Contains(res.Unchecked, "gateways") != want || slices.Contains(res.Unchecked, "httproutes") != want {
			t.Errorf("installed %v: unchecked = %v", installed, res.Unchecked)
		}
	}
}
