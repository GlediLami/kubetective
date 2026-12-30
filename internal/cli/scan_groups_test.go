package cli

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	k8scollect "github.com/GlediLami/kubetective/internal/collect/kubernetes"
	"github.com/GlediLami/kubetective/internal/scan"
)

// An incident with two reasons and one problem beside them, with the real engine:
// a node is gone, a database is down, and one image has a wrong tag.
func biggerIncident() ([]runtime.Object, []workload) {
	var objs []runtime.Object
	var ws []workload
	at := func(w workload, node int) workload {
		w.spec.NodeName = fmt.Sprintf("node-%d", node)
		return w
	}
	for i := range 5 {
		status, reason := corev1.ConditionTrue, "KubeletReady"
		if i == 4 {
			status, reason = corev1.ConditionUnknown, "NodeStatusUnknown"
		}
		objs = append(objs, &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("node-%d", i), Labels: map[string]string{"topology.kubernetes.io/zone": fmt.Sprintf("eu-%d", i%2)}},
			Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: status, Reason: reason, Message: "Kubelet stopped posting node status.", LastTransitionTime: ago(12 * time.Minute)}}}})
	}
	for i := range 20 {
		ws = append(ws, at(healthy(fmt.Sprintf("fine-%02d", i)), i%4))
	}
	for i, n := range []string{"cart", "mail", "search"} {
		w := at(notReady(n, nil), 4)
		w.status.Conditions[0].LastTransitionTime = ago(time.Duration(11-i) * time.Minute)
		ws = append(ws, w)
	}
	ws = append(ws, at(brokenImage("db"), 0))
	for i, n := range []string{"orders", "billing", "invoices"} {
		ws = append(ws, at(notReady(n, nil, corev1.EnvVar{Name: "DB_URL", Value: "postgres://db:8080"}), i+1))
	}
	return objs, append(ws, at(brokenImage("report"), 3))
}

func TestScanOfABiggerIncident(t *testing.T) {
	objs, ws := biggerIncident()
	c := cluster(objs, ws...)
	deployments, _ := c.AppsV1().Deployments("prod").List(context.Background(), metav1.ListOptions{})
	for _, d := range deployments.Items {
		d.Status.Replicas = 1
		_, _ = c.AppsV1().Deployments("prod").UpdateStatus(context.Background(), &d, metav1.UpdateOptions{})
	}
	res, err := scan.Run(context.Background(), c, newEngine(k8scollect.New(c)), scan.Options{Since: 30 * time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	var text bytes.Buffer
	res.Text(&text)
	if testing.Verbose() {
		fmt.Println(&text)
	}
	got := map[string]string{}
	for _, g := range res.Groups {
		got[g.ID] = g.Basis + " " + strings.ReplaceAll(strings.Join(g.Workloads, " "), "deployment/prod/", "") + " " + g.Who.Label()
	}
	if len(got) != 2 || got["service/prod/db"] != "verdict billing invoices orders unclear" || got["node/node-4"] != "verdict cart mail search platform" {
		t.Errorf("groups = %v\n%s", got, &text)
	}
	for _, it := range res.Items {
		if n := it.Target.Name; (n == "report" || n == "db") && it.Group != "" {
			t.Errorf("%s belongs to %s", n, it.Group)
		}
	}
}
