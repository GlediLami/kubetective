package cli

import (
	"strings"
	"testing"

	"github.com/GlediLami/kubetective/internal/alert"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/pkg/api"
)

func TestSameCause(t *testing.T) {
	const db = "Upstream dependency: service db has no ready endpoints"
	for name, tt := range map[string]struct {
		category model.HypothesisCategory
		a, b     string
		same     bool
	}{
		"another pod, another try":      {model.CatUpstream, db + " (pod db-f5b5fdf8b-zhhf9: ImagePullBackOff)", db + " (pod db-f5b5fdf8b-ht47k: ErrImagePull)", true},
		"another pod of a StatefulSet":  {model.CatUpstream, db + " (pod db-0: NotReady)", db + " (pod db-1: CrashLoopBackOff)", true},
		"the crash loop runs again":     {model.CatUpstream, db + " (pod db-0: exit code 1)", db + " (pod db-0: CrashLoopBackOff)", true},
		"out of memory in a crash loop": {model.CatUpstream, db + " (pod db-0: OOMKilled)", db + " (pod db-0: CrashLoopBackOff)", true},
		"out of memory after an error":  {model.CatUpstream, db + " (pod db-0: Error)", db + " (pod db-0: OOMKilled)", false},
		"no image, then a crash":        {model.CatUpstream, db + " (pod db-0: ImagePullBackOff)", db + " (pod db-0: CrashLoopBackOff)", false},
		"no image, then Pending":        {model.CatUpstream, db + " (pod db-0: ImagePullBackOff)", db + " (pod db-0: Pending)", false},
		"scaled to 0":                   {model.CatUpstream, db + " (pod db-0: ImagePullBackOff)", db + ", because deployment/db is scaled to 0", false},
		"another service behind it":     {model.CatUpstream, db + ", because it waits for service a, which is also down", db + ", because it waits for service b, which is also down", false},
		"another port":                  {model.CatUpstream, "Wrong port: this workload calls service db on port 5433, and the service only has port 5432", "Wrong port: this workload calls service db on port 5434, and the service only has port 5432", false},
		"the node, later":               {model.CatNodeDown, "Node node-7 is not ready: its kubelet stopped answering, since 2026-10-01 11:00 UTC", "Node node-7 is not ready: its kubelet stopped answering, since 2026-10-01 11:20 UTC. Pods stay Pending, because no other node fits them", true},
		"the node, for another reason":  {model.CatNodeDown, "Node node-7 is not ready: its kubelet stopped answering", "Node node-7 is not ready: the container runtime does not answer", false},
		"another node":                  {model.CatNodeDown, "Node node-7 is not ready", "Node node-8 is not ready", false},
		"a disk, another volume on it":  {model.CatStorage, "The disk of node node-7 is full. The application writes to a", "The disk of node node-7 is full. The application writes to b", true},
		"inodes and not space":          {model.CatStorage, "The volume of PersistentVolumeClaim data (10Gi) is full", "The volume of PersistentVolumeClaim data (10Gi) has no inodes left. It holds too many files", false},
		"counts and ages":               {model.CatCustom, "It failed 3 times in 40s, last at 11:02 UTC, 1 of 3 pods", "It failed 12 times in 2m, last at 11:09 UTC, 2 of 3 pods", true},
		"another rule of a webhook":     {model.CatCreateBlocked, `Pods of deployment/prod/a cannot be created: the admission webhook x denied the request: label "team" is missing`, `Pods of deployment/prod/a cannot be created: the admission webhook x denied the request: label "cost" is missing`, false},
		"another exit code":             {model.CatCrashLoop, "Application crash loop: container exits repeatedly (exit codes [1])", "Application crash loop: container exits repeatedly (exit codes [2])", false},
		"a name with a pod in the text": {model.CatScheduling, "The pod has no node", "The pod wants no node", false},
	} {
		of := func(claim string) cause {
			return causeOf(&api.InvestigationResult{Incident: &model.IncidentSummary{}, Hypotheses: []model.Hypothesis{{ID: "x", Category: tt.category, Claim: claim, Score: &model.ScoreBreakdown{Score: 0.9}}}})
		}
		if a, b := of(tt.a), of(tt.b); a.same(b) != tt.same || b.same(a) != tt.same {
			t.Errorf("%s: same is %v, want %v\n%+v\n%+v", name, !tt.same, tt.same, a, b)
		}
	}
}

// The pod behind a service gets a new name and tries its image again and again.
func TestQuietPeriodWhileThePodBehindTries(t *testing.T) {
	c := newChat()
	says := func(state string) {
		c.other = map[string]model.Hypothesis{"svc-a": {Claim: "Upstream dependency: service db has no ready endpoints" + state}}
	}
	says(" (pod db-f5b5fdf8b-zhhf9: ImagePullBackOff)")
	c.post(t, on("svc-a"))
	says(" (pod db-f5b5fdf8b-ht47k: ErrImagePull)")
	if got := c.post(t, on("svc-a")); got != "" {
		t.Errorf("nothing is new:\n%s", got)
	}
	says(" (pod db-f5b5fdf8b-ht47k: OOMKilled)")
	if got := c.post(t, on("svc-a")); !strings.Contains(got, "the cause reads different now: Upstream dependency: service db has no ready endpoints (pod db-f5b5fdf8b-ht47k: OOMKilled)") {
		t.Errorf("another cause:\n%s", got)
	}
	if got := c.post(t, on("svc-a")); got != "" {
		t.Errorf("said twice:\n%s", got)
	}
}

// A node that is down since another minute is no other cause.
func TestQuietPeriodWithTheTimeOfANode(t *testing.T) {
	c := newChat()
	since := func(s string) {
		c.other = map[string]model.Hypothesis{"a": {ID: "nodenotready.node-7", Category: model.CatNodeDown, Claim: "Node node-7 is not ready" + s}}
	}
	since(": its kubelet stopped answering, since 2026-10-01 11:40 UTC")
	c.post(t, []alert.Single{on("a")}...)
	since(": its kubelet stopped answering, since 2026-10-01 11:58 UTC")
	if got := c.post(t, on("a")); got != "" {
		t.Errorf("only the time is new:\n%s", got)
	}
	since(": the container runtime does not answer, since 2026-10-01 11:58 UTC")
	if got := c.post(t, on("a")); !strings.Contains(got, "runtime") {
		t.Errorf("another reason:\n%s", got)
	}
}
