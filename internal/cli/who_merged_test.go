package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/record"
	"github.com/GlediLami/kubetective/internal/report"
	"github.com/GlediLami/kubetective/pkg/api"
)

func shortText(t *testing.T, res *api.InvestigationResult) string {
	t.Helper()
	var b bytes.Buffer
	if err := renderShort(&b, res, nil); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// wantShort compares with the text without its line breaks.
func wantShort(t *testing.T, res *api.InvestigationResult, parts ...string) {
	t.Helper()
	text := shortText(t, res)
	flat := strings.Join(strings.Fields(text), " ")
	for _, p := range parts {
		if !strings.Contains(flat, p) {
			t.Errorf("no %q in:\n%s", p, text)
		}
	}
}

func TestWhoOfAJobWithAController(t *testing.T) {
	yes := true
	res := diagnoseWith(t, fake.NewSimpleClientset(suspendedJob(func(j *batchv1.Job) {
		j.Labels = nil
		j.OwnerReferences = []metav1.OwnerReference{{APIVersion: "jobset.x-k8s.io/v1alpha2", Kind: "JobSet", Name: "nightly", UID: "o", Controller: &yes}}
	})), extensions{}, "job", "train")
	wantWho(t, res.Who, model.SideUnclear, "JobSet nightly holds the Job back")
	wantShort(t, res, "NEXT: read what JobSet nightly waits for", "CHECK: kubectl get job train -n prod")
	// Nobody holds this one back.
	wantWho(t, diagnoseWith(t, fake.NewSimpleClientset(suspendedJob(func(j *batchv1.Job) { j.Labels = nil })), extensions{}, "job", "train").Who, model.SideWorkload, "spec.suspend")
}

func TestWhoWhenKedaHasNoWork(t *testing.T) {
	so := customObj("keda.sh/v1alpha1", "ScaledObject", "prod", "so", map[string]any{
		"spec":   map[string]any{"scaleTargetRef": map[string]any{"name": "prices"}},
		"status": map[string]any{"conditions": []any{cond("Active", "False", "ScalerNotActive", "")}}})
	ext := extensions{served: []string{"keda.sh/v1alpha1"}, objects: []runtime.Object{so}}
	for _, target := range [][2]string{{"service", "prices"}, {"deployment", "shop"}} {
		res := diagnoseWith(t, shopAndPrices(atZero(0, nil)), ext, target[0], target[1])
		wantWho(t, res.Who, model.SideUnclear, "one of its triggers is active")
		wantShort(t, res, "Do not scale deployment/prices up by hand", "CHECK: kubectl get endpointslices -l kubernetes.io/service-name=prices -n prod")
	}
}

func TestWhoAfterADeploy(t *testing.T) {
	shop := func() runtime.Object {
		return syncedNow(argoApp("shop", "Degraded", "prod", "a"), "deployment.apps/a serverside-applied")
	}
	t.Run("the workload shows it", func(t *testing.T) {
		res := gitopsDiagnose(t, false, "deployment", "a", shop())
		wantWho(t, res.Who, model.SideUnclear, "Argo CD application shop deployed revision 9f2c1a7d, and the broken pods run a version from that deploy")
		wantShort(t, res, "NEXT: revert revision 9f2c1a7d in Git, from where Argo CD application shop applies it", "CHECK: kubectl rollout status deployment/a -n prod")
		if strings.Contains(shortText(t, res), "HINT") {
			t.Error("a proven deploy is no hint")
		}
	})
	t.Run("and its log decides", func(t *testing.T) {
		facts := gitopsDiagnose(t, false, "deployment", "a", shop()).Observations
		for line, side := range map[string]model.Side{"panic: SIGNING_KEY is not set": model.SideWorkload, "error: dial tcp 10.0.0.5:5432: connect: connection refused": model.SideUnclear} {
			log := factOn(model.ResourceRef{Kind: "pod", Namespace: "prod", Name: "a-abc12-x1"}, "log.snippet", payload{"container": "app", "lines": []any{line}, "line_count": 1})
			res, err := newEngine(record.NewReplayCollector(append(facts[:len(facts):len(facts)], log))).Investigate(context.Background(), &api.InvestigationRequest{Target: model.ResourceRef{Kind: "deployment", Namespace: "prod", Name: "a"}})
			if err != nil {
				t.Fatal(err)
			}
			wantWho(t, res.Who, side, "")
		}
	})
	t.Run("nothing shows it", func(t *testing.T) {
		c := cluster(nil, crashing("a"))
		refuse(c, func(verb, resource, _ string) bool { return verb == "list" && resource == "replicasets" })
		res := gitopsDiagnoseIn(t, c, false, "pod", "a-abc12-x1", syncedNow(argoApp("shop", "Degraded", "prod", "a"), "deployment.apps/a configured"))
		if res.Who.Side == model.SideWorkload && strings.Contains(res.Who.Reason, "deploy") {
			t.Errorf("blamed for a deploy without proof: %+v", res.Who)
		}
		wantShort(t, res, "HINT: Argo CD application shop deployed revision 9f2c1a7d 2 minutes before the failure. Nothing shows that it changed a.")
		text := shortText(t, res)
		if strings.Contains(text, "whether Argo CD application shop changed") {
			t.Errorf("the hint stands there twice:\n%s", text)
		}
	})
}

// Kubernetes copies the pull secrets of the ServiceAccount into the pod.
func TestPullSecretsAreRecordedByName(t *testing.T) {
	w := brokenImage("api")
	w.status.ContainerStatuses[0].State = waiting("ImagePullBackOff", "Back-off pulling image: 403 Forbidden")
	res := diagnose(t, cluster(nil, w), "deployment", "api")
	wantWho(t, res.Who, model.SideUnclear, "the pod has no pull secret")
	wantShort(t, res, "a pull secret, or a role of the node")
	w.spec.ImagePullSecrets = []corev1.LocalObjectReference{{Name: "regcred"}}
	res = diagnose(t, cluster(nil, w), "deployment", "api")
	wantWho(t, res.Who, model.SideWorkload, "pull secret regcred")
	wantShort(t, res, "and the pull secret regcred")
	// A pod that pulls its image needs no such fact.
	for _, o := range diagnose(t, cluster(nil, crashing("api")), "deployment", "api").Observations {
		if _, ok := o.Payload["pull_secrets"]; ok {
			t.Errorf("recorded without a reason: %+v", o)
		}
	}
}

// Nobody reads a line that stands on every report.
func TestControlPlaneIsNamedOnlyWhereItMatters(t *testing.T) {
	for file, want := range map[string]bool{"oom-after-deploy": false, "quota-exceeded": false, "crashloop": false, "node-not-ready": true, "live-lb-pending": true, "scaled-to-zero-on-purpose": true} {
		res := replayScenario(t, file)
		if got := strings.Contains(shortText(t, res), "control plane"); got != want {
			t.Errorf("%s: named in the short report = %v", file, got)
		}
		var md bytes.Buffer
		if err := report.Markdown(&md, res); err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(md.String(), "control plane"); got != want {
			t.Errorf("%s: named in markdown = %v", file, got)
		}
		if !strings.Contains(mustJSON(t, res), `"control plane"`) {
			t.Errorf("%s: not in the JSON", file)
		}
	}
}

func TestReplayOfAFileHasNoRecordLine(t *testing.T) {
	res := replayScenario(t, "crashloop")
	res.Meta.RecordID = "/tmp/x/record.jsonl"
	if text := shortText(t, res); strings.Contains(text, "RECORD:") || !strings.Contains(text, "kubetective replay /tmp/x/record.jsonl --details") {
		t.Errorf("a file:\n%s", text)
	}
	res.Meta.RecordID = "/home/x/incidents/incident-1754575200-checkout.jsonl"
	if text := shortText(t, res); !strings.Contains(text, "RECORD: incident-1754575200-checkout\n") {
		t.Errorf("a record of the store:\n%s", text)
	}
}

func replayScenario(t *testing.T, name string) *api.InvestigationResult {
	t.Helper()
	file, err := os.Open(filepath.Join("..", "..", "scenarios", name, "record.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	inc, err := record.Read(file, name)
	if err != nil {
		t.Fatal(err)
	}
	res, err := replay(context.Background(), inc)
	if err != nil {
		t.Fatal(err)
	}
	return res
}
