package cli

import (
	"strings"
	"testing"

	batchv1 "k8s.io/api/batch/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/pkg/api"
)

func queuedJob(t *testing.T, reason, message string, more ...runtime.Object) *api.InvestigationResult {
	t.Helper()
	w := kueueWorkload("v1beta2", "w", "job-uid-1", true, cond("QuotaReserved", "False", reason, message))
	return diagnoseWith(t, fake.NewSimpleClientset(append(more, suspendedJob(func(*batchv1.Job) {}))...), extensions{served: []string{"kueue.x-k8s.io/v1beta2"}, objects: []runtime.Object{w}}, "job", "train")
}

// A full queue, a queue that is not there and a Job that never fits have
// different owners.
func TestWhoOfAJobInAQueue(t *testing.T) {
	const tooBig = "couldn't assign flavors to pod set main: insufficient quota for cpu in flavor default, previously considered podsets requests (0) + current podset request (500m) > maximum capacity (100m)"
	for _, c := range []struct {
		reason, message string
		side            model.Side
		why             string
	}{
		{"WaitingForQuota", noQuota, model.SideSetup, "the queue has no free quota"},
		{"ExceedsMaxQuota", tooBig, model.SideWorkload, "asks for more than its whole Kueue queue can give"},
		{"Pending", tooBig, model.SideWorkload, "asks for more than its whole Kueue queue can give"},
		{"Misconfigured", "LocalQueue nope doesn't exist", model.SideUnclear, "The name can be wrong, or nobody created the queue"},
		{"Misconfigured", "ClusterQueue main doesn't exist", model.SideSetup, "points to a ClusterQueue that does not exist"},
		{"Misconfigured", "Workload namespace doesn't match ClusterQueue selector", model.SideUnclear, "The Job or its queue can be wrong"},
	} {
		res := queuedJob(t, c.reason, c.message)
		wantWho(t, res.Who, c.side, c.why)
		wantShort(t, res, "CHECK: kubectl get job train -n prod")
	}
}

func TestNoteOfAWorkloadAtZeroInTheShortReport(t *testing.T) {
	res := diagnose(t, shopAndPrices(atZero(0, nil)), "deployment", "prices")
	wantShort(t, res, "NOTE: deployment/prod/prices has 0 replicas, so it runs no pods. No mark shows who set that.")
	if text := shortText(t, res); strings.Contains(text, "Nothing wrong") || strings.Contains(text, "WHO ACTS") || res.Check != "" {
		t.Errorf("a note is no fault:\n%s", text)
	}
}

func TestAdviceForAGitWorkloadKeepsWhatItNames(t *testing.T) {
	short := shortText(t, replayScenario(t, "live-flux-later-commit"))
	flat := strings.Join(strings.Fields(short), " ")
	if !strings.Contains(flat, `log says: "FATAL: disk table corrupt"`) || !strings.Contains(flat, `NEXT: fix what that line of the log of deployment/workload-1 names. If the fix is in deployment/workload-1, change it in Git`) {
		t.Error(short)
	}
	flat = strings.Join(strings.Fields(shortText(t, replayScenario(t, "live-flux-change-not-applied"))), " ")
	if !strings.Contains(flat, "Nothing wrong was found. HINT: the newest change of Flux Kustomization") || strings.Contains(flat, "NOT CHECKED") {
		t.Error(flat)
	}
}
