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
	k8stesting "k8s.io/client-go/testing"

	"github.com/GlediLami/kubetective/internal/model"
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
