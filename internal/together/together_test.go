package together

import (
	"testing"

	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/pkg/api"
)

func result(cat model.HypothesisCategory, id, claim string, score float64, obs ...model.Observation) *api.InvestigationResult {
	return &api.InvestigationResult{
		Incident:     &model.IncidentSummary{Target: model.ResourceRef{Kind: "deployment", Namespace: "prod", Name: "web"}},
		Hypotheses:   []model.Hypothesis{{ID: id, Category: cat, Claim: claim, Score: &model.ScoreBreakdown{Score: score}}},
		Observations: obs,
	}
}

// waiting has the two facts of the collector: the state does not name the image.
func waiting(image string) []model.Observation {
	return []model.Observation{
		{Kind: "container.spec", Payload: map[string]any{"container": "sidecar", "image": "quay.io/other:1"}},
		{Kind: "container.spec", Payload: map[string]any{"container": "app", "image": image}},
		{Kind: "container.waiting", Payload: map[string]any{"container": "app", "reason": "ImagePullBackOff"}},
	}
}

func TestOf(t *testing.T) {
	for name, c := range map[string]struct {
		res  *api.InvestigationResult
		want string
	}{
		"nothing":                 {nil, ""},
		"no verdict":              {&api.InvestigationResult{Incident: &model.IncidentSummary{}}, ""},
		"node":                    {result(model.CatNodeDown, "nodenotready.node-7", "Node node-7 is not ready", 0.9), "node/node-7"},
		"node, not sure":          {result(model.CatNodeDown, "nodenotready.node-7", "Node node-7 is not ready", 0.7), ""},
		"webhook refuses":         {result(model.CatCreateBlocked, "x", "Pods cannot be created: the admission webhook check.example.com denied them", 0.9), "admission/check.example.com"},
		"webhook is silent":       {result(model.CatCreateBlocked, "x", "Pods cannot be created: the admission webhook check.example.com does not answer", 0.9), "admission/check.example.com"},
		"quota has its namespace": {result(model.CatCreateBlocked, "x", "Pods cannot be created: the quota compute is used up (requested 1)", 0.9), "admission/prod/compute"},
		"another refusal":         {result(model.CatCreateBlocked, "x", "Pods cannot be created: serviceaccount \"x\" not found", 0.9), ""},
		"missing image":           {result(model.CatImage, "x", "Image pull failure: manifest unknown: not found", 0.9, waiting("ghcr.io/a/b:1")...), "image/ghcr.io/a/b:1"},
		"registry is silent":      {result(model.CatImage, "x", "Image pull failure: dial tcp: lookup ghcr.io: i/o timeout", 0.9, waiting("ghcr.io/a/b:1")...), "registry/ghcr.io"},
		"no message about why":    {result(model.CatImage, "x", "Image pull failure: ImagePullBackOff (Back-off pulling image)", 0.9, waiting("ghcr.io/a/b:1")...), ""},
		"pressure":                {result(model.CatNode, "nodepressure.node-7", "Node node-7 is under pressure (DiskPressure)", 0.9), "node/node-7"},
		"disk of a node":          {result(model.CatStorage, "diskfull.x", "The disk of node node-7 is full. The application writes to the emptyDir volume tmp, which is on that disk", 0.9), "node/node-7"},
		"volume":                  {result(model.CatStorage, "diskfull.x", "The volume of PersistentVolumeClaim data (10Gi) is full", 0.9), "volume/prod/data"},
		"volume, quota":           {result(model.CatStorage, "diskfull.x", "The storage behind PersistentVolumeClaim data (10Gi) takes no more, because a quota is used up", 0.9), "volume/prod/data"},
		"disk without a name":     {result(model.CatStorage, "diskfull.x", "The disk of the node is full, so the kubelet cannot start the pod", 0.9), ""},
		"disk, volume not known":  {result(model.CatStorage, "diskfull.x", "The application has no space left to write. The log does not say on which volume", 0.9), ""},
		// A bug of its own looks the same in two workloads, and is not shared.
		"crash":  {result(model.CatCrashLoop, "x", "Container app crashes", 0.95), ""},
		"config": {result(model.CatMissingConfig, "x", "Missing ConfigMap settings", 0.95), ""},
		// An object that is not there is missing for everybody who needs it.
		"missing ConfigMap":     {result(model.CatMissingConfig, "x", `Missing ConfigMap "env": the pod references it and cannot start without it`, 0.9), "configmap/prod/env"},
		"missing Secret":        {result(model.CatMissingSecret, "x", `Missing Secret "env": the pod references it and cannot start without it`, 0.9), "secret/prod/env"},
		"missing key":           {result(model.CatMissingSecret, "x", `Missing key "a" in Secret "env": the pod references it and cannot start without it`, 0.9), "secret/prod/env"},
		"key of an unnamed one": {result(model.CatMissingSecret, "x", `Missing key "a" in a mounted Secret: the pod references it and cannot start without it`, 0.9), ""},
		"limit of a LimitRange": {result(model.CatStorage, "x", "the pod used more ephemeral storage than its limit and was evicted, set by LimitRange small and not by the workload", 0.9), "limitrange/prod/small"},
		"limit of its own":      {result(model.CatStorage, "x", "the pod used more ephemeral storage than its limit and was evicted", 0.9), ""},
		"missing, not sure":     {result(model.CatMissingConfig, "x", `Missing ConfigMap "env": the pod references it and cannot start without it`, 0.6), ""},
	} {
		got := ""
		if cause := Of(c.res); cause != nil {
			got = cause.Key()
			if cause.Text == "" || cause.Next == "" {
				t.Errorf("%s: %+v says too little", name, cause)
			}
		}
		if got != c.want {
			t.Errorf("%s: got %q, want %q", name, got, c.want)
		}
	}
}

func TestRegistryOf(t *testing.T) {
	for image, want := range map[string]string{
		"nginx": "docker.io", "team/app:1": "docker.io", "ghcr.io/a/b:1": "ghcr.io", "localhost/a": "localhost", "reg:5000/a": "reg:5000",
	} {
		if got := RegistryOf(image); got != want {
			t.Errorf("%s: got %s, want %s", image, got, want)
		}
	}
}

// A group blames a workload only when the facts of each member do.
func TestWhoOfAGroup(t *testing.T) {
	workload := &model.Who{Side: model.SideWorkload, Reason: "The tag does not exist."}
	platform := &model.Who{Side: model.SidePlatform, Reason: "The node is not ready."}
	for name, c := range map[string]struct {
		members []*model.Who
		want    model.Side
	}{
		"all have a fact":   {[]*model.Who{workload, workload}, model.SideWorkload},
		"one has none":      {[]*model.Who{workload, {Side: model.SideUnclear}}, model.SideUnclear},
		"one has no answer": {[]*model.Who{workload, nil}, model.SideUnclear},
		"two owners":        {[]*model.Who{workload, platform}, model.SideUnclear},
		"other workloads":   {[]*model.Who{workload, {Side: model.SideWorkload, Resource: "deployment/prod/db"}}, model.SideUnclear},
		"all platform":      {[]*model.Who{platform, platform}, model.SidePlatform},
	} {
		if got := Who(c.members); got.Side != c.want {
			t.Errorf("%s: %s, want %s", name, got.Side, c.want)
		}
	}
}

func TestJoinKeysOfOneObject(t *testing.T) {
	lacks := func(key string) *Cause { return &Cause{Kind: ConfigMap, Name: "prod/env", Lacks: key} }
	for _, c := range []struct {
		keys       []string
		text, next string
	}{
		{[]string{"", ""}, "ConfigMap env does not exist in namespace prod", "create ConfigMap env in namespace prod, or correct the name in the workloads"},
		{[]string{"b", "a", "b"}, "ConfigMap env in namespace prod does not have the keys a, b", "add the keys a, b to ConfigMap env in namespace prod, or correct the workloads"},
		{[]string{"a", ""}, "ConfigMap env in namespace prod was missing for some of them, and does not have the key a", "check that ConfigMap env in namespace prod exists and has the key a"},
	} {
		var in []*Cause
		for _, k := range c.keys {
			in = append(in, lacks(k))
		}
		if got := Join(in); got.Text != c.text || got.Next != c.next {
			t.Errorf("%v: %q, %q", c.keys, got.Text, got.Next)
		}
	}
}
