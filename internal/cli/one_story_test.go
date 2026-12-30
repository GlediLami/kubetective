package cli

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/GlediLami/kubetective/internal/alert"
	"github.com/GlediLami/kubetective/internal/alertgroup"
	"github.com/GlediLami/kubetective/internal/changes"
	"github.com/GlediLami/kubetective/internal/report"
)

// A node that went down and came back is the same story in a scan, in the
// investigation of the node and in the changes.
func TestRestartOfANodeHasOneStory(t *testing.T) {
	node := nodeReadySince("node-a", 8*time.Minute)
	objs := append(onNode("node-a", "kindnet", 1, "Unknown", 255, 9*time.Minute), onNode("node-a", "dns", 1, "Unknown", 255, 9*time.Minute)...)
	boot := event("node-a", "Rebooted", "Node node-a has been rebooted, boot id: 3f1c", 8)
	boot.Name, boot.Namespace = "node-a.1", "default"
	boot.InvolvedObject = corev1.ObjectReference{Kind: "Node", Name: "node-a", UID: "node-a"}
	c := answerLogs(fake.NewSimpleClientset(append(objs, node, boot)...))

	r, text := scanOf(t, c, nil)
	if len(r.Notes) != 1 {
		t.Fatalf("scan:\n%s", text)
	}
	story, _, _ := strings.Cut(r.Notes[0], ". 2 workload(s) on it")
	if !strings.HasPrefix(story, "node node-a, or only its container runtime, restarted at ") || !strings.Contains(story, "It is ready again since ") {
		t.Errorf("scan: %s", r.Notes[0])
	}

	res := diagnoseNodeOn(t, "node-a", c)
	if n := res.Incident.Note; n != story+". 2 pod(s) on it restarted with it" {
		t.Errorf("investigate: %q\nscan: %q", n, story)
	}
	if topHypothesis(res) != nil {
		t.Errorf("a node that is back is no fault: %s", topHypothesis(res).Claim)
	}

	l, err := changes.List(context.Background(), c, changes.Options{Now: testNow, Since: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	if l.Text(&b); !strings.Contains(b.String(), "restarted. The kubelet reports a new boot") {
		t.Errorf("changes:\n%s", &b)
	}
}

// One pod that a runtime lost says nothing about its node.
func TestOneLostPodIsNoRestartOfANode(t *testing.T) {
	c := answerLogs(fake.NewSimpleClientset(append(onNode("node-a", "kindnet", 1, "Unknown", 255, 9*time.Minute), nodeReadySince("node-a", 90*time.Hour))...))
	if res := diagnoseNodeOn(t, "node-a", c); res.Incident.Note != "" {
		t.Errorf("%q", res.Incident.Note)
	}
}

// The cause of a workload on a silent node says which node it is and since when, and
// the next step goes to the node.
func TestNodeThatDoesNotReport(t *testing.T) {
	objs, ws := downNode()
	since := ago(12 * time.Minute).UTC().Format("2006-01-02 15:04 UTC")
	res := diagnose(t, cluster(objs, ws...), "deployment", "api")
	if h := topHypothesis(res); !strings.Contains(h.Claim, "node-a") || !strings.Contains(h.Claim, "since "+since) {
		t.Errorf("claim %s", h.Claim)
	}
	if a := advice(t, res); !strings.Contains(a, "kubetective investigate node/node-a") || strings.Contains(a, "kubectl describe node") {
		t.Errorf("next: %s", a)
	}
	r, text := scanOf(t, cluster(objs, ws...), nil)
	if len(r.Groups) != 1 || !strings.Contains(strings.Join(r.Groups[0].Facts, "\n"), "the node is not ready since "+since) || strings.Count(strings.Join(r.Groups[0].Facts, "\n"), since) != 1 {
		t.Errorf("the group says it once:\n%s", text)
	}
	if strings.Contains(text, "kubectl describe node") || !strings.Contains(text, "kubetective investigate node/node-a") || !strings.Contains(text, since) {
		t.Errorf("scan:\n%s", text)
	}
}

// An alert about a pod that had no time to start does not hear that all is well.
func TestAlertAboutAPodThatStarts(t *testing.T) {
	young := notReady("new", nil)
	young.spec.NodeName, young.age = "node-b", 20*time.Second
	young.status.Conditions[0].LastTransitionTime = ago(20 * time.Second)
	objs, ws := downNode()
	p, err := alert.Parse(alert.Alertmanager, []byte(`{"alerts":[`+strings.Join([]string{podAlert("api"), podAlert("web"), podAlert("new")}, ",")+`]}`))
	if err != nil {
		t.Fatal(err)
	}
	ans, err := alertgroup.Run(context.Background(), p, alertgroup.Options{Investigate: answers(cluster(objs, append(ws, young)...))})
	if err != nil {
		t.Fatal(err)
	}
	text := report.Group(ans.Group, ans.Results[0].Meta, nil)
	if len(ans.Group.NotExplained) != 1 || !strings.Contains(ans.Group.NotExplained[0].Reason, "too early to say") {
		t.Errorf("%s", text)
	}
}
