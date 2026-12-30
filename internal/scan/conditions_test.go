package scan

import (
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/yaml"
)

// The status objects have the types, the states and the reasons that the code of
// each operator writes.
func TestStatusOfKnownOperators(t *testing.T) {
	long := now.Add(-time.Hour).Format(time.RFC3339)
	cond := func(typ, status, reason, message string) string {
		return `{type: ` + typ + `, status: "` + status + `", reason: "` + reason + `", message: "` + message + `", lastTransitionTime: "` + long + `"}`
	}
	list := func(conds ...string) string {
		out := "\nconditions:\n"
		for _, c := range conds {
			out += "- " + c + "\n"
		}
		return out
	}
	const quiet = ""
	for name, c := range map[string]struct{ kind, status, want string }{
		// Percona adds a condition for each state and leaves the old ones at True.
		"percona, blind test 02": {"MySQLCluster", "state: error" + list(cond("ready", "True", "", ""), cond("error", "True", "ErrorReconcile", "volume cannot shrink")), "error ErrorReconcile: volume cannot shrink"},
		"percona pxc fails":      {"PerconaXtraDBCluster", "state: error" + list(cond("initializing", "True", "", ""), cond("ready", "True", "", ""), cond("error", "True", "ErrorReconcile", "a"), cond("ready", "True", "", ""), cond("error", "True", "ErrorReconcile", "b")), "error ErrorReconcile: b"},
		"percona starts":         {"PerconaXtraDBCluster", "state: initializing" + list(cond("initializing", "True", "", "")), quiet},
		"percona is ready":       {"PerconaXtraDBCluster", "state: ready" + list(cond("initializing", "True", "", ""), cond("ready", "True", "", "")), quiet},
		"percona recovered":      {"PerconaServerMongoDB", "state: ready" + list(cond("error", "True", "ErrorReconcile", "old"), cond("initializing", "True", "", ""), cond("ready", "True", "", "")), quiet},
		"percona starts again":   {"PerconaServerMongoDB", "state: initializing" + list(cond("error", "True", "ErrorReconcile", "old"), cond("initializing", "True", "", "")), quiet},
		"percona after a pause":  {"PerconaServerMongoDB", "state: error" + list(cond("paused", "True", "RSPaused", ""), cond("error", "True", "ErrorReconcile", "x")), "error ErrorReconcile: x"},

		"strimzi not ready":   {"Kafka", list(cond("NotReady", "True", "InvalidResourceException", "no storage")), "NotReady InvalidResourceException: no storage"},
		"strimzi warns":       {"Kafka", list(cond("Warning", "True", "DeprecatedFields", "old field"), cond("Ready", "True", "", "")), quiet},
		"cnpg not ready":      {"Cluster", "phase: Failing over" + list(cond("Ready", "False", "ClusterIsNotReady", "Cluster Is Not Ready")), "Ready ClusterIsNotReady: Cluster Is Not Ready"},
		"cnpg is healthy":     {"Cluster", "phase: Cluster in healthy state" + list(cond("Ready", "True", "ClusterIsReady", ""), cond("ConsistentSystemID", "True", "Unique", ""), cond("NoPromotableInstance", "False", "", "")), quiet},
		"crossplane fails":    {"Bucket", list(cond("Synced", "False", "ReconcileError", "AccessDenied"), cond("Ready", "True", "Available", "")), "Synced ReconcileError: AccessDenied"},
		"crossplane is ready": {"Bucket", list(cond("Synced", "True", "ReconcileSuccess", ""), cond("Ready", "True", "Available", "")), quiet},
		"eck is red":          {"Elasticsearch", "health: red\nphase: ApplyingChanges" + list(cond("ReconciliationComplete", "False", "", ""), cond("ElasticsearchIsReachable", "True", "", "")), "health red: "},
		"eck works":           {"Elasticsearch", "health: yellow\nphase: ApplyingChanges" + list(cond("ReconciliationComplete", "False", "", ""), cond("RunningDesiredVersion", "False", "", "")), quiet},
		"rabbitmq fails":      {"RabbitmqCluster", list(cond("AllReplicasReady", "True", "AllPodsAreReady", ""), cond("ClusterAvailable", "True", "AtLeastOneEndpointAvailable", ""), cond("NoWarnings", "True", "NoWarnings", ""), cond("ReconcileSuccess", "False", "Error", "shrink")), "ReconcileSuccess Error: shrink"},
		"rabbitmq is down":    {"RabbitmqCluster", list(cond("AllReplicasReady", "False", "NotAllPodsReady", "0/3"), cond("ClusterAvailable", "False", "NoEndpointsAvailable", ""), cond("ReconcileSuccess", "True", "Success", "")), "AllReplicasReady NotAllPodsReady: 0/3"},
		"rabbitmq warns":      {"RabbitmqCluster", list(cond("AllReplicasReady", "True", "", ""), cond("ClusterAvailable", "True", "", ""), cond("NoWarnings", "False", "MemoryRequestAndLimitDifferent", ""), cond("ReconcileSuccess", "Unknown", "Initialising", "")), quiet},
		"zalando fails":       {"postgresql", "PostgresClusterStatus: UpdateFailed", "PostgresClusterStatus UpdateFailed: "},
		"zalando runs":        {"postgresql", "PostgresClusterStatus: Running", quiet},
		"rollout is invalid":  {"Rollout", "phase: Degraded" + list(cond("InvalidSpec", "True", "InvalidSpec", "selector"), cond("Available", "True", "", "")), "InvalidSpec InvalidSpec: selector"},
		"rollout, no quota":   {"Rollout", "phase: Degraded" + list(cond("Available", "True", "", ""), cond("ReplicaFailure", "True", "FailedCreate", "quota")), "ReplicaFailure FailedCreate: quota"},
		"rollout goes on":     {"Rollout", "phase: Progressing" + list(cond("Available", "True", "", ""), cond("Progressing", "True", "ReplicaSetUpdated", ""), cond("Completed", "False", "", ""), cond("ReplicaFailure", "False", "", "")), quiet},
		"kubevirt fails":      {"VirtualMachine", "printableStatus: Starting" + list(cond("Failure", "True", "FailedCreate", "no disk")), "Failure FailedCreate: no disk"},
		"kubevirt runs":       {"VirtualMachine", "printableStatus: Running" + list(cond("Ready", "True", "", ""), cond("LiveMigratable", "False", "DisksNotLiveMigratable", ""), cond("RestartRequired", "True", "", "")), quiet},
		"cluster api":         {"Cluster", "phase: Provisioned" + list(cond("Available", "False", "NotAvailable", "machine m-1"), cond("RollingOut", "False", "", "")), "Available NotAvailable: machine m-1"},
		"cluster api scales":  {"Cluster", "phase: Provisioned" + list(cond("Available", "True", "", ""), cond("ScalingUp", "True", "", ""), cond("Remediating", "False", "", ""), cond("Paused", "False", "NotPaused", "")), quiet},

		"operator sdk":         {"Widget", list(cond("Running", "True", "", ""), cond("ReconcileError", "True", "LastReconcileCycleFailed", "x")), "ReconcileError LastReconcileCycleFailed: x"},
		"in capitals":          {"Widget", list(cond("ERROR", "True", "R", "x"), cond("READY", "True", "", "")), "ERROR R: x"},
		"no error":             {"Widget", list(cond("error", "False", "", ""), cond("NoError", "True", "", ""), cond("ErrorBudgetHealthy", "True", "", "")), quiet},
		"a setting":            {"Widget", list(cond("RestartOnFailure", "True", "", ""), cond("TolerateFailure", "True", "", "")), quiet},
		"only phases":          {"Widget", list(cond("initializing", "True", "", ""), cond("progressing", "True", "", ""), cond("reconciling", "True", "", "")), quiet},
		"small letters, false": {"Widget", list(cond("ready", "False", "NoLeader", "x")), "ready NoLeader: x"},
	} {
		u := &unstructured.Unstructured{Object: map[string]any{"kind": c.kind, "metadata": map[string]any{"creationTimestamp": now.Add(-24 * time.Hour).Format(time.RFC3339)}}}
		var st map[string]any
		if err := yaml.Unmarshal([]byte(c.status), &st); err != nil {
			t.Fatalf("%s: %v\n%s", name, err, c.status)
		}
		u.Object["status"] = st
		got := ""
		if v, f := (Conditions{}).judge(u, now); v == bad {
			got = f.typ + " " + f.reason + ": " + f.message
		} else if v == young {
			got = "young"
		}
		if got != c.want {
			t.Errorf("%s: got %q, want %q", name, got, c.want)
		}
	}
}

func TestIgnoreAFaultType(t *testing.T) {
	c := Conditions{Bad: map[string]string{"MySQLCluster/error": "ignore", "ReconcileError": "ignore"}}
	for typ, want := range map[string]string{"error": "", "ReconcileError": "", "SyncError": "True", "ready": "False"} {
		if got := c.bad("MySQLCluster", typ); got != want {
			t.Errorf("%s = %q, want %q", typ, got, want)
		}
	}
}

// An operator that says error has tried and failed. One that only says not ready
// can still be at work.
func TestAnErrorDoesNotWaitAsLongAsNotReady(t *testing.T) {
	for name, c := range map[string]struct {
		typ, status, reason string
		age                 time.Duration
		cfg                 Conditions
		want                verdictOf
	}{
		"error after 6 minutes":     {"error", "True", "ErrorReconcile", 6 * time.Minute, Conditions{}, bad},
		"error after 2 minutes":     {"error", "True", "ErrorReconcile", 2 * time.Minute, Conditions{}, young},
		"a type of the operator":    {"ReconcileError", "True", "", 4 * time.Minute, Conditions{}, bad},
		"invalid spec":              {"InvalidSpec", "True", "", 4 * time.Minute, Conditions{}, bad},
		"not ready after 6 minutes": {"Ready", "False", "NoLeader", 6 * time.Minute, Conditions{}, young},
		"degraded while it starts":  {"Degraded", "True", "", 6 * time.Minute, Conditions{}, young},
		"Strimzi, NotReady":         {"NotReady", "True", "", 6 * time.Minute, Conditions{}, young},
		"still creating":            {"error", "True", "Creating", 6 * time.Minute, Conditions{}, young},
		"a time of the user wins":   {"error", "True", "ErrorReconcile", 6 * time.Minute, Conditions{Grace: 15 * time.Minute}, young},
	} {
		u := &unstructured.Unstructured{Object: map[string]any{"kind": "Widget", "status": map[string]any{"conditions": []any{map[string]any{
			"type": c.typ, "status": c.status, "reason": c.reason, "message": "x", "lastTransitionTime": now.Add(-c.age).Format(time.RFC3339),
		}}}}}
		if got, _ := c.cfg.judge(u, now); got != c.want {
			t.Errorf("%s: got %v, want %v", name, got, c.want)
		}
	}
}
