package cli

import (
	"fmt"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	storagev1 "k8s.io/api/storage/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/pkg/api"
)

func cordon1(n *corev1.Node) { n.Spec.Unschedulable = true }

// fullBudget selects the pods of an app and needs all of them.
func fullBudget(name, app string, change ...func(*policyv1.PodDisruptionBudget)) *policyv1.PodDisruptionBudget {
	b := &policyv1.PodDisruptionBudget{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "prod", CreationTimestamp: ago(time.Hour)},
		Spec:   policyv1.PodDisruptionBudgetSpec{Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": app}}},
		Status: policyv1.PodDisruptionBudgetStatus{ExpectedPods: 1, CurrentHealthy: 1, DesiredHealthy: 1}}
	for _, c := range change {
		c(b)
	}
	return b
}

// A cluster can have more nodes, and more volumes, than one list gives.
func TestDrainInABigCluster(t *testing.T) {
	c := nodeCluster([]runtime.Object{goodNode("node-a", cordon1), fullBudget("api", "api")}, healthy("api"))
	c.PrependReactor("list", "nodes", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, &corev1.NodeList{ListMeta: metav1.ListMeta{Continue: "more"}}, nil
	})
	c.PrependReactor("list", "volumeattachments", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, &storagev1.VolumeAttachmentList{ListMeta: metav1.ListMeta{Continue: "more"}}, nil
	})
	wantTop(t, diagnose(t, c, "deployment", "api"), model.CatDrain, "The drain of node node-a cannot finish")
	res := diagnoseNodeOn(t, "node-a", c)
	wantTop(t, res, model.CatDrain, "The drain of node node-a cannot finish")
	if gaps := fmt.Sprint(res.EvidenceGaps); !strings.Contains(gaps, "volumeattachments") || !strings.Contains(gaps, "only the first 5000 are read") {
		t.Errorf("gaps = %s", gaps)
	}
	small := nodeCluster([]runtime.Object{goodNode("node-a", cordon1), fullBudget("api", "api")}, healthy("api"))
	if gaps := fmt.Sprint(diagnoseNodeOn(t, "node-a", small).EvidenceGaps); strings.Contains(gaps, "volumeattachments") {
		t.Errorf("gaps = %s", gaps)
	}
}

// The node itself could be read, so the right to list all of them does not matter.
func TestDrainWithoutTheListOfNodes(t *testing.T) {
	c := nodeCluster([]runtime.Object{goodNode("node-a", cordon1), fullBudget("api", "api")}, healthy("api"))
	refuse(c, func(verb, resource, _ string) bool { return verb == "list" && resource == "nodes" })
	wantTop(t, diagnoseNodeOn(t, "node-a", c), model.CatDrain, "The drain of node node-a cannot finish")
}

// The first pod of the namespace is on a node that is fine, the second is not.
func TestRefusedBudgetsOfASecondPod(t *testing.T) {
	for cordoned, want := range map[string]bool{"node-b": true, "": false} {
		node := func(name string) runtime.Object {
			return goodNode(name, func(n *corev1.Node) { n.Spec.Unschedulable = name == cordoned })
		}
		c := nodeCluster([]runtime.Object{node("node-a"), node("node-b"), copyOn("node-b", healthy("api"))}, healthy("api"))
		refuse(c, kinds("poddisruptionbudgets"))
		gaps := fmt.Sprint(investigateTarget(t, c, model.ResourceRef{Kind: "deployment", Namespace: "prod", Name: "api"}).EvidenceGaps)
		if strings.Contains(gaps, "poddisruptionbudgets") != want {
			t.Errorf("cordoned %q: %s", cordoned, gaps)
		}
	}
}

func withRoom(b *policyv1.PodDisruptionBudget) {
	b.Status = policyv1.PodDisruptionBudgetStatus{ExpectedPods: 2, CurrentHealthy: 2, DesiredHealthy: 1, DisruptionsAllowed: 1}
}

func TestDrainWithTwoBudgets(t *testing.T) {
	cluster := func(change func(*corev1.Node), objs ...runtime.Object) *fake.Clientset {
		return nodeCluster(append(objs, goodNode("node-a", change)), healthy("api"))
	}
	// A budget with the name of the workload is the usual case, and one of them can be full.
	for name, budgets := range map[string][]runtime.Object{
		"both have room": {fullBudget("api", "api", withRoom), fullBudget("old", "api", withRoom)},
		"one is full":    {fullBudget("api", "api"), fullBudget("old", "api", withRoom)},
	} {
		c := cluster(cordon1, budgets...)
		for what, res := range map[string]*api.InvestigationResult{"node": diagnoseNodeOn(t, "node-a", c), "deployment": diagnose(t, c, "deployment", "api")} {
			t.Run(name+"/"+what, func(t *testing.T) {
				wantTop(t, res, model.CatDrain, "The drain of node node-a cannot finish: the PodDisruptionBudgets api and old select the same pods of deployment/prod/api, and Kubernetes evicts no pod that has more than one")
				if len(res.Hypotheses) != 1 {
					t.Errorf("%d causes", len(res.Hypotheses))
				}
				wantWho(t, res.Who, model.SideWorkload, "only one of them may select its pods")
				if a := res.Recommendations[0]; !strings.HasPrefix(a.Action, "keep one of the PodDisruptionBudgets api and old") || !strings.Contains(a.Reason, "more replicas do not help") {
					t.Errorf("next = %+v", a)
				}
				if res.Check != "kubectl get pdb -n prod" {
					t.Errorf("check = %q", res.Check)
				}
			})
		}
	}
	quiet(t, diagnose(t, cluster(nil, fullBudget("api", "api", withRoom), fullBudget("old", "api", withRoom)), "deployment", "api"))
	quiet(t, diagnose(t, cluster(cordon1, fullBudget("api", "api", withRoom), fullBudget("old", "other", withRoom)), "deployment", "api"))
}

// Two workloads on one node, each with budgets of its own.
func TestTwoDrainsHaveTwoNames(t *testing.T) {
	c := nodeCluster([]runtime.Object{goodNode("node-a", cordon1), fullBudget("one", "api"), fullBudget("twice-a", "web", withRoom), fullBudget("twice-b", "web", withRoom)}, healthy("api"), healthy("web"))
	res := diagnoseNodeOn(t, "node-a", c)
	if len(res.Hypotheses) != 2 {
		t.Fatalf("%d causes", len(res.Hypotheses))
	}
	wantWho(t, res.Who, model.SideUnclear, "PodDisruptionBudget one allows no eviction")
	wantWho(t, res.Who, model.SideUnclear, "the PodDisruptionBudgets twice-a and twice-b select")
	if strings.Contains(res.Who.Reason, "The drain of node") {
		t.Errorf("reason = %q", res.Who.Reason)
	}
}

func TestDrainWithABudgetThatJustChanged(t *testing.T) {
	uncounted := func(age time.Duration) runtime.Object {
		return fullBudget("api", "api", func(b *policyv1.PodDisruptionBudget) { b.Generation, b.CreationTimestamp = 1, ago(age) })
	}
	const gap = "too early to judge: PodDisruptionBudget api was made or changed less than a minute ago"
	api := model.ResourceRef{Kind: "deployment", Namespace: "prod", Name: "api"}
	c := nodeCluster([]runtime.Object{goodNode("node-a", cordon1), uncounted(20 * time.Second)}, healthy("api"))
	res := investigateTarget(t, c, api)
	if len(res.Hypotheses) != 0 || !strings.Contains(fmt.Sprint(res.EvidenceGaps), gap) {
		t.Errorf("%+v %v", res.Hypotheses, res.EvidenceGaps)
	}
	wantShort(t, res, "NOT CHECKED: PodDisruptionBudget api, which changed a moment ago")
	res = diagnoseNodeOn(t, "node-a", c)
	wantTop(t, res, model.CatNodeUnusable, "is cordoned")
	if len(res.Hypotheses) != 1 || !strings.Contains(fmt.Sprint(res.EvidenceGaps), gap) {
		t.Errorf("%+v %v", res.Hypotheses, res.EvidenceGaps)
	}
	// A controller that never counts is a problem, and a node that takes pods is none.
	old := nodeCluster([]runtime.Object{goodNode("node-a", cordon1), uncounted(10 * time.Minute)}, healthy("api"))
	wantTop(t, diagnose(t, old, "deployment", "api"), model.CatDrain, "because it has not counted its pods")
	quiet(t, diagnose(t, nodeCluster([]runtime.Object{goodNode("node-a", nil), uncounted(20 * time.Second)}, healthy("api")), "deployment", "api"))
}
