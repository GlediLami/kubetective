package recommend

import (
	"strings"
	"testing"

	"github.com/GlediLami/kubetective/internal/model"
)

// The advice names the object that the facts name. The claims are the sentences of
// the analyzers.
func TestAdviceNamesTheObject(t *testing.T) {
	on := func(node string) model.Observation {
		return model.Observation{ID: "n", Kind: "pod.state", Resource: model.ResourceRef{Kind: "pod", Namespace: "prod", Name: "api-1"}, Payload: map[string]any{"node": node}}
	}
	label := func(key, text string) map[string]string { return map[string]string{key: text} }
	for name, tc := range map[string]struct {
		cat    model.HypothesisCategory
		claim  string
		labels map[string]string
		want   string
	}{
		"gpu memory": {model.CatGPU, "The memory of the GPU is full. This is not the memory limit of the container",
			label("line", `log: "CUDA out of memory. Tried to allocate 2.50 GiB. GPU 0 has a total capacity of 7.79 GiB of which 1.12 GiB is free."`),
			"use a smaller model or batch in pod/prod/api-1, or a GPU with more memory. It asked for 2.50 GiB, and 1.12 GiB of 7.79 GiB were free"},
		"gpu memory, short log": {model.CatGPU, "The memory of the GPU is full", label("line", "out of memory"), "use a smaller model or batch in pod/prod/api-1, or a GPU with more memory."},
		"gpu driver":            {model.CatGPU, "The GPU driver of the node does not fit the CUDA version of the image", nil, "use an image for the GPU driver of node node-1"},
		"no adapter": {model.CatAutoscaling, "The autoscaler a cannot scale b: it cannot read the metric queue_depth, because no metrics adapter serves the external metrics API", nil,
			"install a metrics adapter that serves queue_depth in the external metrics API, or use another metric in hpa/api-1"},
		"no metrics-server":  {model.CatAutoscaling, "The autoscaler a cannot scale b: the resource metrics API does not answer", nil, "repair metrics-server"},
		"hpa at max":         {model.CatHPA, "Workload deployment/web is pinned at the HPA maximum (10 replicas)", nil, "raise maxReplicas of hpa/api-1 above 10"},
		"storage class":      {model.CatPVC, `PersistentVolumeClaim data cannot bind: storageclass.storage.k8s.io "fast" not found`, nil, "create the StorageClass fast"},
		"volume":             {model.CatVolumeAttach, "Volume pvc-1 is still attached to another node", nil, "find the node that still holds volume pvc-1"},
		"init":               {model.CatInit, "Blocked start: init container wait-db has not finished", nil, "read what init container wait-db waits for: kubectl logs -c wait-db api-1 -n prod"},
		"drain":              {model.CatDrain, "The drain of node node-1 cannot finish: x", nil, "run one more pod behind PodDisruptionBudget api-1"},
		"partition":          {model.CatRollout, "x", label("held", "partition 2, and only pods from that number on are updated"), "lower the partition of pod/prod/api-1 below 2"},
		"finalizer":          {model.CatTerminating, "x is stuck in Terminating", label("finalizers", "finalizer: example.com/drain"), "find the controller for the finalizer example.com/drain"},
		"emptyDir":           {model.CatStorage, `Storage limit exceeded: the pod wrote more than 16Mi to emptyDir volume "scratch" and was evicted`, nil, "raise the sizeLimit of volume scratch above 16Mi"},
		"network plugin":     {model.CatNetwork, "The pod gets no network: the network plugin (CNI) fails on its node", nil, "check the network plugin on node node-1"},
		"node pressure":      {model.CatNode, "Node node-9 is under pressure (DiskPressure)", nil, "find what fills node node-9 (DiskPressure)"},
		"webhook":            {model.CatCreateBlocked, "Pods of x cannot be created: the admission webhook policy.example.com denied the pod", nil, "change what the admission webhook policy.example.com refuses"},
		"pod security":       {model.CatCreateBlocked, `Pods of x cannot be created: the pod breaks the Pod Security level "restricted:latest"`, nil, "make the pod fit the Pod Security level restricted:latest"},
		"operator":           {model.CatCustomResource, "x", map[string]string{"state": "Database db is not ready", "operator": "db-operator, which looks like its operator, is down"}, "repair the operator db-operator first. It looks after Database db"},
		"scheduler message":  {model.CatScheduling, "Pod cannot be scheduled: 0/1 nodes are available: 1 Insufficient memory.", nil, "add a node with free memory"},
		"proven deploy":      {model.CatConfig, "x", label("gitops", "Argo CD application shop deployed revision 9f2c1a7d 2 minutes before the failure"), "roll back revision 9f2c1a7d of Argo CD application shop in Git"},
		"state of an app":    {model.CatConfig, "x", label("gitops", "gitops: Degraded, OutOfSync"), "compare pod/prod/api-1 with Git"},
		"managed by":         {model.CatSuspended, "x", label("managedby", "spec.managedBy is example.com/batch"), "read the log of the controller example.com/batch. Do not change spec.suspend"},
		"a queue":            {model.CatSuspended, "x", label("queue", "queue-name is team-a"), "wait for the queue team-a"},
		"cluster dns":        {model.CatDNS, "x", label("coredns", "CoreDNS has no ready pods"), "repair the cluster DNS"},
		"a name in the logs": {model.CatDNS, "x", label("log", "no such host"), "check the name that the log cannot resolve"},
		"pods not ready":     {model.CatService, "Service x has no ready endpoints", nil, "fix the service selector"},
		// The sentence is unknown, so the advice of the table stays.
		"unknown sentence": {model.CatHPA, "something new", nil, "raise maxReplicas or fix pod/api-1"},
	} {
		res := result(tc.cat, tc.claim, tc.labels, on("node-1"))
		recs := For(res)
		if len(recs) == 0 || !strings.HasPrefix(recs[0].Action, tc.want) {
			t.Errorf("%s: %+v\nwant %q", name, recs, tc.want)
		}
	}
}

// Somebody pastes the command, and a record can come from anywhere.
func TestAdviceHasNoUnsafeCommand(t *testing.T) {
	for _, res := range []struct {
		cat    model.HypothesisCategory
		claim  string
		labels map[string]string
	}{
		{model.CatInit, "Blocked start: init container a;id has not finished", nil},
		{model.CatNetwork, "the network plugin (CNI) fails on its node", nil},
		{model.CatCustomResource, "x", map[string]string{"state": "Data;id db is not ready"}},
		{model.CatSuspended, "x", map[string]string{"controller": "its controller is Job;id x"}},
	} {
		r := result(res.cat, res.claim, res.labels, model.Observation{ID: "n", Kind: "pod.state", Resource: model.ResourceRef{Kind: "pod", Namespace: "prod", Name: "api-1"}, Payload: map[string]any{"node": "n;id"}})
		if recs := For(r); len(recs) == 0 || strings.Contains(recs[0].Action, "kubectl") && strings.Contains(recs[0].Action, ";id") {
			t.Errorf("%s: %+v", res.cat, recs)
		}
	}
}

func TestAdviceForAFailedJob(t *testing.T) {
	res := result(model.CatJob, "Job backup failed: its container exits with code 3", nil)
	res.Hypotheses[0].ID, res.Incident.Target = "job-failure.backup", model.ResourceRef{Kind: "job", Namespace: "prod", Name: "backup"}
	if got, want := For(res)[0].Action, "read why job/backup exits: kubectl logs job/backup -n prod. Then fix it, then create the Job again"; got != want {
		t.Errorf("%q, want %q", got, want)
	}
}

// The app is where the message of the GitOps tool stands.
func TestAdviceForAHintNamesTheApp(t *testing.T) {
	app := model.ResourceRef{Kind: "application", Namespace: "prod", Name: "shop"}
	res := result(model.CatConfig, "x", map[string]string{"hint": "Argo CD application shop could not apply api"},
		model.Observation{ID: "g", Kind: "gitops.state", Resource: app, Payload: map[string]any{"kind": "Application", "app_namespace": "argocd", "controller": "argocd"}})
	res.Hypotheses[0].ID = "config-regression.shop"
	res.Incident.Target = app
	if got, want := For(res)[0].Action, "read why Argo CD application shop fails: kubectl describe applications.argoproj.io shop -n argocd"; got != want {
		t.Errorf("%q, want %q", got, want)
	}
}
