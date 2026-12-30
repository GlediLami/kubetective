package recommend

import (
	"strings"
	"testing"

	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/pkg/api"
)

func result(cat model.HypothesisCategory, claim string, lines map[string]string, obs ...model.Observation) *api.InvestigationResult {
	h := model.Hypothesis{ID: string(cat) + ".api-1", Category: cat, Claim: claim, Score: &model.ScoreBreakdown{Score: 0.9, Margin: 60}}
	for key, label := range lines {
		id := "x.api-1." + key
		h.Evidence = append(h.Evidence, id)
		h.Score.Lines = append(h.Score.Lines, model.ScoreLine{EvidenceID: id, Label: label, Delta: 30})
	}
	pod := model.ResourceRef{Kind: "pod", Namespace: "prod", Name: "api-1"}
	obs = append(obs, model.Observation{ID: "p", Kind: "pod.state", Resource: pod})
	return &api.InvestigationResult{
		Incident:     &model.IncidentSummary{Target: pod},
		Hypotheses:   []model.Hypothesis{h},
		Observations: obs,
	}
}

func TestConcreteStep(t *testing.T) {
	for name, tc := range map[string]struct {
		res  *api.InvestigationResult
		want string
	}{
		"a missing key":    {result(model.CatMissingConfig, `Missing key "LOG_LEVEL" in ConfigMap "pay-config": the pod references it`, nil), "add LOG_LEVEL to ConfigMap pay-config"},
		"a missing object": {result(model.CatMissingSecret, `Missing Secret "stripe": the pod references it`, nil), "create Secret stripe, or fix the name in pod/api-1"},
		"a log that names the error": {result(model.CatCrashLoop, "CrashLoopBackOff", map[string]string{"logs": `log: "panic: DB_URL is not set"`}),
			`fix what the log of pod/api-1 names: "panic: DB_URL is not set"`},
		"a log line that is no error": {result(model.CatCrashLoop, "CrashLoopBackOff", map[string]string{"logs": `log: "listening on 8080"`}),
			"read why pod/api-1 exits: kubectl logs api-1 -n prod --previous. Then fix it"},
		"nothing to name": {result(model.CatStorage, "The pod was evicted", nil), "raise the volume or ephemeral-storage limit"},
	} {
		recs := For(tc.res)
		if len(recs) != 1 || !strings.HasPrefix(recs[0].Action, tc.want) {
			t.Errorf("%s: %+v, want %q", name, recs, tc.want)
		}
	}
	// The advice of a custom rule and of a controller that acts on purpose stay.
	own := result(model.CatMissingConfig, `Missing key "A" in ConfigMap "b": x`, nil)
	own.Hypotheses[0].Action = "ask the vault team"
	if got := For(own)[0].Action; got != "ask the vault team" {
		t.Errorf("custom rule: %q", got)
	}
}

func TestCheckCommand(t *testing.T) {
	owner := func(kind, name, up, upName string) model.Observation {
		return model.Observation{ID: name, Kind: "resource.owner", Resource: model.ResourceRef{Kind: kind, Namespace: "prod", Name: name},
			Payload: map[string]any{"owner_kind": up, "owner_name": upName}}
	}
	// The pod is replaced by the fix, so the command asks for its workload.
	res := result(model.CatImage, "ImagePullBackOff", nil, owner("pod", "api-1", "ReplicaSet", "api-7f"), owner("replicaset", "api-7f", "Deployment", "api"))
	if got := Check(res); got != "kubectl rollout status deployment/api -n prod" {
		t.Errorf("pod of a deployment: %q", got)
	}
	if got := Check(result(model.CatImage, "ImagePullBackOff", nil)); got != "kubectl get pod api-1 -n prod" {
		t.Errorf("bare pod: %q", got)
	}
	// A held rollout never finishes, so rollout status would hang.
	held := result(model.CatRollout, "paused", nil)
	held.Incident.Target = model.ResourceRef{Kind: "deployment", Namespace: "prod", Name: "api"}
	if got := Check(held); got != "kubectl get deployment api -n prod" {
		t.Errorf("held: %q", got)
	}
	healthy := result(model.CatImage, "", nil)
	healthy.Hypotheses = nil
	if got := Check(healthy); got != "" {
		t.Errorf("healthy: %q", got)
	}
	// Somebody pastes this into a shell, and a record can come from anywhere.
	evil := result(model.CatImage, "", nil)
	evil.Hypotheses[0].ID = "image.x;id"
	evil.Incident.Target.Name, evil.Observations[0].Resource.Name = "x;id", "x;id"
	if got := Check(evil); got != "" {
		t.Errorf("a name with a shell command: %q", got)
	}
}
