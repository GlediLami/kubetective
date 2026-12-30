package recommend

import (
	"strings"
	"testing"

	"github.com/GlediLami/kubetective/internal/model"
)

func scored(category model.HypothesisCategory) model.Hypothesis {
	return model.Hypothesis{
		ID:       string(category) + ".checkout-7f84c9",
		Claim:    "test",
		Category: category,
		Score:    &model.ScoreBreakdown{Score: 0.9},
		Evidence: []string{"e1", "e2"},
	}
}

func TestForTopKnownCategories(t *testing.T) {
	target := model.ResourceRef{Kind: "deployment", Namespace: "prod", Name: "checkout"}
	cases := []struct {
		cat   model.HypothesisCategory
		risk  model.Risk
		check string
	}{
		{model.CatMemory, model.RiskMedium, "roll back"},
		{model.CatConfig, model.RiskMedium, "roll back"},
		{model.CatCrashLoop, model.RiskMedium, "inspect"},
		{model.CatImage, model.RiskLow, "verify"},
		{model.CatScheduling, model.RiskLow, "read what the scheduler says"},
		{model.CatNode, model.RiskHigh, "evict"},
		{model.CatProbe, model.RiskLow, "probe"},
		{model.CatPVC, model.RiskMedium, "storage class"},
		{model.CatService, model.RiskMedium, "selector"},
		{model.CatHPA, model.RiskLow, "maxReplicas"},
	}
	for _, tc := range cases {
		h := scored(tc.cat)
		recs := ForTop(&h, target)
		if len(recs) != 1 {
			t.Fatalf("%s: recommendations = %d, want 1", tc.cat, len(recs))
		}
		r := recs[0]
		if r.Risk != tc.risk {
			t.Errorf("%s: risk = %s, want %s", tc.cat, r.Risk, tc.risk)
		}
		if r.Action == "" || r.Reason == "" {
			t.Errorf("%s: action/reason must be non-empty", tc.cat)
		}
		// Evidence-linked: the recommendation must cite the hypothesis evidence.
		if len(r.Evidence) != 2 || r.Evidence[0] != "e1" {
			t.Errorf("%s: evidence links = %v, want [e1 e2]", tc.cat, r.Evidence)
		}
		if !contains(r.Action, tc.check) {
			t.Errorf("%s: action %q missing %q", tc.cat, r.Action, tc.check)
		}
	}
}

func TestForTopUnknownAndNil(t *testing.T) {
	target := model.ResourceRef{Kind: "deployment", Name: "checkout"}
	h := scored(model.CatDNS)
	if recs := ForTop(&h, target); len(recs) != 0 {
		t.Fatalf("unknown category must yield no recommendations, got %v", recs)
	}
	if recs := ForTop(nil, target); recs != nil {
		t.Fatalf("nil hypothesis must yield nil recommendations")
	}
	if recs := ForTop(&model.Hypothesis{Category: model.CatMemory}, target); recs != nil {
		t.Fatalf("unscored hypothesis must yield nil recommendations")
	}
}

func contains(s, sub string) bool {
	return len(s) >= len(sub) && indexOf(s, sub) >= 0
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

// The advice for what is paused on purpose depends on the evidence, and only on
// the last part of its id.
func TestPausedOnPurpose(t *testing.T) {
	advice := func(cat model.HypothesisCategory, evidence ...string) string {
		h := &model.Hypothesis{ID: "x.api", Category: cat, Score: &model.ScoreBreakdown{Score: 0.9}, Evidence: evidence}
		return ForTop(h, model.ResourceRef{Kind: "job", Name: "api"})[0].Action
	}
	for _, c := range []struct {
		cat      model.HypothesisCategory
		evidence []string
		want     string
	}{
		{model.CatSuspended, []string{"suspended.api.flag"}, "set spec.suspend to false"},
		{model.CatSuspended, []string{"suspended.api.queue.flag"}, "set spec.suspend to false"}, // the Job is called api.queue
		{model.CatSuspended, []string{"suspended.api.flag", "suspended.api.queue"}, "wait for the queue"},
		{model.CatSuspended, []string{"suspended.api.flag", "suspended.api.queue", "suspended.api.deactivated"}, "spec.active"},
		{model.CatScaledDown, []string{"service.api.scaled"}, "scale the workload up"},
		{model.CatScaledDown, []string{"service.api.scaled", "service.api.onpurpose"}, "do not scale it up by hand"},
		{model.CatUpstream, []string{"upstream.api.onpurpose"}, "do not scale it up by hand"},
	} {
		if got := advice(c.cat, c.evidence...); !strings.Contains(got, c.want) {
			t.Errorf("%v: %q, want %q", c.evidence, got, c.want)
		}
	}
}

func TestNamed(t *testing.T) {
	web := model.ResourceRef{Kind: "deployment", Namespace: "prod", Name: "web"}
	for cat, want := range map[model.HypothesisCategory]string{
		model.CatProbe:  "for deployment/prod/web: fix the probe",
		model.CatMemory: "roll back deployment/prod/web to",
		model.CatDNS:    "look at deployment/prod/web",
		model.CatCustom: "look at deployment/prod/web",
	} {
		h := scored(cat)
		got := Named(ForTop(&h, web), &h, web)
		if len(got) != 1 || !strings.HasPrefix(got[0].Action, want) || len(got[0].Evidence) != 2 {
			t.Errorf("%s: %+v", cat, got)
		}
	}
	h := scored(model.CatRouting)
	ns := model.ResourceRef{Kind: "namespace", Name: "prod"}
	if got := Named(ForTop(&h, ns), &h, ns); strings.Contains(got[0].Action, "namespace") {
		t.Errorf("a namespace is no workload: %q", got[0].Action)
	}
}

// The key "missing" of a Certificate is not the one of a Kueue queue.
func TestCertificateNeedsNoQueue(t *testing.T) {
	h := scored(model.CatCertificate)
	h.Evidence = []string{"certificate.web.missing"}
	if got := ForTop(&h, model.ResourceRef{Kind: "namespace", Name: "prod"}); !strings.Contains(got[0].Action, "Certificate") {
		t.Errorf("%q", got[0].Action)
	}
}
