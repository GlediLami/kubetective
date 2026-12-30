package cli

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/GlediLami/kubetective/internal/alert"
	"github.com/GlediLami/kubetective/internal/alertgroup"
	"github.com/GlediLami/kubetective/internal/changes"
	k8scollect "github.com/GlediLami/kubetective/internal/collect/kubernetes"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/report"
	"github.com/GlediLami/kubetective/pkg/api"
)

// downNode is a node whose kubelet is silent, with two workloads on it.
func downNode() ([]runtime.Object, []workload) {
	n := goodNode("node-a", func(n *corev1.Node) {
		n.Status.Conditions = []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionUnknown, Reason: "NodeStatusUnknown", Message: "Kubelet stopped posting node status.", LastTransitionTime: ago(12 * time.Minute)}}
	})
	var ws []workload
	for _, name := range []string{"api", "web"} {
		w := notReady(name, nil)
		w.spec.NodeName = "node-a"
		w.status.Conditions[0].LastTransitionTime = ago(11 * time.Minute)
		ws = append(ws, w)
	}
	return []runtime.Object{n, goodNode("node-b", nil)}, ws
}

const nodeAlert = `{"status":"firing","labels":{"alertname":"KubeNodeNotReady","node":"node-a","condition":"Ready","job":"kube-state-metrics","namespace":"monitoring","pod":"kube-state-metrics-7d9f-x2x"}}`

func podAlert(name string) string {
	return fmt.Sprintf(`{"status":"firing","labels":{"alertname":"KubePodNotReady","namespace":"prod","pod":"%s-abc12-x1"}}`, name)
}

func answers(c *fake.Clientset) func(context.Context, model.ResourceRef, *model.FiringAlert) (*api.InvestigationResult, error) {
	return func(ctx context.Context, target model.ResourceRef, f *model.FiringAlert) (*api.InvestigationResult, error) {
		res, err := newEngine(k8scollect.New(c)).Investigate(ctx, &api.InvestigationRequest{Target: target, Window: api.Since(30 * time.Minute)})
		if res != nil {
			res.Alert = f
		}
		return res, err
	}
}

// From the alert about a node to the answer of investigate node, alone and
// together with the alerts of the workloads on it.
func TestAlertAboutANode(t *testing.T) {
	objs, ws := downNode()
	c := cluster(objs, ws...)
	ask := answers(c)
	parse := func(alerts ...string) *alert.Payload {
		p, err := alert.Parse(alert.Alertmanager, []byte(`{"alerts":[`+strings.Join(alerts, ",")+`]}`))
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	p := parse(nodeAlert)
	if p.Target != (model.ResourceRef{Kind: "node", Name: "node-a"}) {
		t.Fatalf("target = %s", p.Target)
	}
	res, err := ask(context.Background(), p.Target, p.Firing())
	if err != nil {
		t.Fatal(err)
	}
	claim := topHypothesis(res).Claim
	if one := report.Plain(res); !strings.HasPrefix(one, "KubeNodeNotReady is firing.\n") || !strings.Contains(one, "\nCause (") || !strings.Contains(one, claim) || strings.Contains(one, "found on the same") {
		t.Errorf("one alert (%s):\n%s", claim, one)
	}

	ans, err := alertgroup.Run(context.Background(), parse(nodeAlert, podAlert("api"), podAlert("web")), alertgroup.Options{Investigate: ask})
	if err != nil {
		t.Fatal(err)
	}
	text := report.Group(ans.Group, ans.Results[0].Meta, nil)
	want := "node" + strings.TrimPrefix(claim, "Node")
	if len(ans.Group.Causes) != 1 || len(ans.Group.Causes[0].Explains) != 3 || len(ans.Group.NotExplained) != 0 || !strings.Contains(text, "): "+want+"\n") ||
		!strings.Contains(text, "Next: look at the node: kubetective investigate node/node-a\n") || !strings.Contains(text, "Who acts: platform. "+res.Who.Reason) {
		t.Errorf("want %q in\n%s", want, text)
	}
}

// Commands in the terminal reach the chosen cluster. What leaves the machine has
// the plain ones.
func TestCommandsOfGroupsAlertsAndChanges(t *testing.T) {
	twoClusters(t) // the current context is prod
	objs, ws := downNode()
	c := cluster(objs, ws...)
	p, err := alert.Parse(alert.Alertmanager, []byte(`{"alerts":[`+nodeAlert+","+podAlert("api")+`]}`))
	if err != nil {
		t.Fatal(err)
	}
	ans, err := alertgroup.Run(context.Background(), p, alertgroup.Options{Investigate: answers(c)})
	if err != nil {
		t.Fatal(err)
	}
	show := func(kubeCtx, format string) string {
		choice, err := chooseCluster("", kubeCtx)
		if err != nil {
			t.Fatal(err)
		}
		var b bytes.Buffer
		if err := renderGroup(&b, format, false, choice, ans); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	out := show("staging", "text")
	if !strings.Contains(out, "kubetective investigate --context staging node/node-a") || !strings.Contains(out, "CHECK: kubectl --context staging get node node-a") {
		t.Errorf("text:\n%s", out)
	}
	for _, out := range []string{show("prod", "text"), show("staging", "json"), show("staging", "markdown"), report.Group(ans.Group, ans.Results[0].Meta, nil)} {
		if strings.Contains(out, "--context") {
			t.Errorf("a context in\n%s", out)
		}
	}
	staging, _ := chooseCluster("", "staging")
	if got := staging.inCommands("kubetective changes -n prod"); got != "kubetective changes --context staging -n prod" {
		t.Error(got)
	}
	// A name of a check in doctor is no command.
	for _, r := range k8scollect.Reads {
		if got := staging.inCommands(r.Lost); got != r.Lost {
			t.Errorf("%q became %q", r.Lost, got)
		}
	}
	c.PrependReactor("list", "deployments", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Group: "apps", Resource: "deployments"}, "", nil)
	})
	_, err = changes.List(context.Background(), c, changes.Options{Now: testNow})
	if err == nil || !strings.Contains(staging.inError(err).Error(), "kubetective changes --context staging -n <namespace>") {
		t.Errorf("a refused list: %v", err)
	}
}

// The name of an EKS context holds an account number. A group answer and a list
// of changes that go to a chat show only the name of the cluster.
func TestGroupAnswerNamesTheClusterSafely(t *testing.T) {
	const arn = "arn:aws:eks:eu-central-1:123456789012:cluster/shop"
	text := report.Group(&model.AlertGroup{Alerts: 2, Targets: 2}, model.ResultMeta{Cluster: arn, ClusterByContext: true}, nil)
	if !strings.Contains(text, "Cluster: shop") || strings.Contains(text, "123456789012") {
		t.Errorf("group:\n%s", text)
	}
	if got := (clusterChoice{context: arn}).headline(); got != "Cluster: shop\n" {
		t.Errorf("changes: %q", got)
	}
}
