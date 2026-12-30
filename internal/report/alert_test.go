package report

import (
	"strings"
	"testing"

	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/pkg/api"
)

var checkout = model.ResourceRef{Kind: "deployment", Namespace: "prod", Name: "checkout"}

// live is a result of a healthy workload, read with the given collectors.
func live(sources ...string) *api.InvestigationResult {
	return &api.InvestigationResult{
		Alert:        &model.FiringAlert{Name: "HighLatency", Provider: "alertmanager"},
		Incident:     &model.IncidentSummary{Target: checkout, Status: "INVESTIGATED"},
		Observations: []model.Observation{{Kind: "pod.state"}, {Kind: "log.snippet", Source: model.SourceRef{System: "k8s"}}},
		Meta:         model.ResultMeta{SourcesConfigured: append([]string{"kubernetes"}, sources...)},
	}
}

func withCause(res *api.InvestigationResult, name string, cat model.HypothesisCategory) *api.InvestigationResult {
	res.Alert.Name = name
	res.Incident.Status, res.Incident.Confidence = "BROKEN", 0.9
	res.Hypotheses = []model.Hypothesis{{Claim: "the claim", Category: cat, Score: &model.ScoreBreakdown{Score: 0.9}}}
	return res
}

func gap(desc string) model.EvidenceGap { return model.EvidenceGap{Description: desc} }

const promTimeout = `collector prometheus failed: Get "http://prom:9090/api/v1/query_range?query=x": context deadline exceeded`

func TestFiringAlertIsNeverCalledFine(t *testing.T) {
	res := live("prometheus")
	res.EvidenceGaps = []model.EvidenceGap{gap(promTimeout), gap(promTimeout)}
	want := "HighLatency is firing. No Kubernetes fault found on deployment/prod/checkout.\nNot checked: Prometheus (timeout), application metrics"
	if got := Plain(res); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
	res.Alert.Name = ""
	if got := Plain(res); !strings.HasPrefix(got, "The alert is firing. No Kubernetes fault found") {
		t.Errorf("no name:\n%s", got)
	}
	var md strings.Builder
	if err := Markdown(&md, res); err != nil || strings.Contains(md.String(), "Nothing is wrong") || !strings.Contains(md.String(), "The alert is firing.") {
		t.Errorf("markdown:\n%s", md.String())
	}
	// A person who asks in Slack has no alert.
	res.Alert, res.EvidenceGaps = nil, nil
	res.Observations = append(res.Observations, model.Observation{Kind: "metric.series"})
	if got := Plain(res); got != "deployment/prod/checkout: no Kubernetes fault found" {
		t.Errorf("command:\n%s", got)
	}
}

func TestUnreadTargetAndUnknownCauseNameTheAlert(t *testing.T) {
	res := live()
	res.Observations, res.Incident.Status = nil, model.StatusNoData
	res.EvidenceGaps = []model.EvidenceGap{gap(`collector kubernetes failed: deployments.apps "checkout" is forbidden: no`)}
	want := "HighLatency is firing.\ndeployment/prod/checkout: no verdict, the target could not be read\nNot checked: Kubernetes (access denied)"
	if got := Plain(res); got != want {
		t.Errorf("got:\n%s", got)
	}
	res = live()
	res.Incident.Status, res.Incident.Unexplained = model.StatusUnknown, []string{"pod/prod/a is not ready"}
	if got := Plain(res); !strings.HasPrefix(got, "HighLatency is firing.\ndeployment/prod/checkout: broken, cause unknown") {
		t.Errorf("got:\n%s", got)
	}
}

func TestNotChecked(t *testing.T) {
	series := model.Observation{Kind: "metric.series"}
	loki := model.Observation{Kind: "log.snippet", Source: model.SourceRef{System: "loki"}}
	cases := []struct {
		name string
		res  func() *api.InvestigationResult
		want string
	}{
		{"not configured", func() *api.InvestigationResult { return live() }, "Prometheus (not configured), application metrics"},
		{"everything answered", func() *api.InvestigationResult {
			r := live("prometheus", "loki")
			r.Observations = append(r.Observations, series, loki)
			return r
		}, "application metrics"},
		{"silent sources", func() *api.InvestigationResult {
			r := live("prometheus", "loki")
			r.Observations = r.Observations[:1]
			return r
		}, "Prometheus (no data for these pods), container logs (none read), Loki (only asked about single pods), application metrics"},
		{"too many", func() *api.InvestigationResult {
			r := live()
			r.EvidenceGaps = []model.EvidenceGap{gap("collector git failed: x"), gap("collector gitops failed: x"), gap("analyzer oom failed: x"), {Description: "long", Expected: "2 kind(s) of custom resources"}}
			return r
		}, "git history (failed), GitOps state (failed), the oom rule (failed), application metrics, 2 more"},
		{"next to a verdict only what failed", func() *api.InvestigationResult {
			r := withCause(live("loki"), "KubePodCrashLooping", model.CatMemory)
			r.EvidenceGaps = []model.EvidenceGap{gap("collector gitops failed: connection refused")}
			return r
		}, "GitOps state (not reachable)"},
		{"metrics of pods that do not exist cannot change a verdict", func() *api.InvestigationResult {
			r := withCause(live("prometheus"), "KubePodCrashLooping", model.CatCreateBlocked)
			r.Observations = nil
			r.EvidenceGaps = []model.EvidenceGap{gap("collector prometheus failed: prometheus collector: no pod targets in prior observations")}
			return r
		}, ""},
		{"reads that failed", func() *api.InvestigationResult {
			r := withCause(live("prometheus"), "KubePodCrashLooping", model.CatMemory)
			r.EvidenceGaps = []model.EvidenceGap{
				{Category: model.GapPermission, Expected: "applications.argoproj.io", Description: "no permission to read applications.argoproj.io. Not checked: changes by Argo CD"},
				{Category: model.GapPermission, Expected: "pods in kube-system", Description: "x"},
				{Category: model.GapReadFailed, Expected: "helmreleases.helm.toolkit.fluxcd.io in flux-system, prod", Description: "could not read y (Timeout). Not checked: z"}}
			r.Observations = append(r.Observations, series)
			return r
		}, "Argo CD (access denied), pods in kube-system (access denied), Flux HelmReleases (timeout)"},
		{"refused logs are named once", func() *api.InvestigationResult {
			r := live("prometheus")
			r.Observations = append(r.Observations[:1:1], series)
			r.EvidenceGaps = []model.EvidenceGap{{Category: model.GapPermission, Expected: "pods/log", Description: "x"}}
			return r
		}, "container logs (access denied), application metrics"},
		{"a replay", func() *api.InvestigationResult {
			r := live()
			r.Meta.SourcesConfigured = []string{"replay"}
			return r
		}, "application metrics"},
	}
	for _, c := range cases {
		if got := NotChecked(c.res()); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
	// Names and URLs in an error can hold the words that are looked for.
	for msg, want := range map[string]string{
		`Get "http://p/?q=timeout-forbidden": connection refused`: "not reachable",
		`pods "not found timeout" is forbidden`:                   "access denied",
		`prometheus query failed (403): x`:                        "access denied",
		`something else`:                                          "failed",
	} {
		if got := failure(msg); got != want {
			t.Errorf("failure(%q) = %q, want %q", msg, got, want)
		}
	}
}

func TestCauseIsOnlyClaimedWhenItFits(t *testing.T) {
	const other, maybe, cause = "Found on the same workload and may not be why the alert fires (90%): the claim", "Found on the same workload (90%): the claim", "Cause (90%): the claim"
	for _, c := range []struct {
		alert string
		cat   model.HypothesisCategory
		want  string
	}{
		{"KubePodCrashLooping", model.CatMemory, cause},
		{"KubePodCrashLooping", model.CatImage, other},
		{"KubePodNotReady", model.CatImage, cause},
		{"KubeJobFailed", model.CatJob, cause},
		{"CPUThrottlingHigh", model.CatCPU, cause},
		{"CPUThrottlingHigh", model.CatImage, other},
		{"KubeDeploymentReplicasMismatch", model.CatCertificate, other},
		{"FIRING:1 KubePodCrashLooping deployment/prod/checkout", model.CatCrashLoop, cause},
		{"HighLatency", model.CatMemory, maybe},
		{"MyKubePodCrashLoopingToo", model.CatMemory, maybe},
		{"KubePodCrashLooping", model.CatCustom, maybe},
		{"", model.CatMemory, maybe},
	} {
		if got := Plain(withCause(live(), c.alert, c.cat)); !strings.Contains(got, "\n"+c.want) {
			t.Errorf("%s with %s:\n%s\nwant %s", c.alert, c.cat, got, c.want)
		}
	}
	res := withCause(live(), "KubePodCrashLooping", model.CatMemory)
	res.Incident.Target = model.ResourceRef{Kind: "namespace", Namespace: "prod", Name: "prod"}
	if got := Plain(res); !strings.Contains(got, "Found in the same namespace (90%)") {
		t.Errorf("namespace:\n%s", got)
	}
	res.Alert = nil
	if got := Plain(res); !strings.Contains(got, cause) {
		t.Errorf("command:\n%s", got)
	}
}

// A context name can hold more than the name of the cluster.
func TestClusterNameInAReply(t *testing.T) {
	const arn = "arn:aws:eks:eu-central-1:123456789012:cluster/shop"
	for name, want := range map[string]string{
		"prod-eu": "prod-eu", "kind_2.local": "kind_2.local",
		arn: "shop", "arn:aws-cn:eks:cn-north-1:123456789012:cluster/shop": "shop",
		"gke_acme-secret-project_europe-west3_prod": "prod",
		"gke_example.com:acme_europe-west3_prod":    "prod",
		// everything else is left out
		"default/api-prod-example-com:6443/jane.doe": "", // oc login
		"jane@" + arn:                      "",
		"jane@shop.eu-central-1.eksctl.io": "",
		"gke_acme-secret-project":          "",
		"gke_acme_zone_jane@prod":          "",
		"team/cluster/shop":                "",
		"prod jane":                        "",
		"":                                 "",
	} {
		meta := model.ResultMeta{Cluster: name, ClusterByContext: true}
		if got := clusterName(meta); got != want {
			t.Errorf("clusterName(%q) = %q, want %q", name, got, want)
		}
		res := live()
		res.Meta = meta
		if got := strings.Contains(Plain(res), "Cluster:"); got != (want != "") {
			t.Errorf("%q: %s", name, Plain(res))
		}
		// The user chose this one.
		if meta.ClusterByContext = false; clusterName(meta) != name {
			t.Errorf("id %q is changed to %q", name, clusterName(meta))
		}
	}
}

func TestClusterAndLink(t *testing.T) {
	res := live()
	res.Meta.Cluster, res.Meta.RecordID = "prod-eu", "/home/x/.kubetective/incidents/incident-1-checkout.jsonl"
	if got := Plain(res); !strings.HasSuffix(got, "\nCluster: prod-eu\nRecord: incident-1-checkout") {
		t.Errorf("got:\n%s", got)
	}
	if got := Link("https://kt.example.com", res); got != "https://kt.example.com/incidents/incident-1-checkout" {
		t.Errorf("link = %q", got)
	}
	if Link("", res) != "" || Link("https://kt.example.com", live()) != "" {
		t.Error("a link without a base URL or a record")
	}
}
