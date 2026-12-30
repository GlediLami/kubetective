package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"

	k8scollect "github.com/GlediLami/kubetective/internal/collect/kubernetes"
	"github.com/GlediLami/kubetective/internal/llm"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/record"
	"github.com/GlediLami/kubetective/internal/scan"
	"github.com/GlediLami/kubetective/pkg/api"
)

const canary = "customer-4711"

// withCanary puts the canary into every log line of a recording, and into the
// termination messages, which can be the end of a log.
func withCanary(obs []model.Observation) (marked bool) {
	for _, o := range obs {
		if lines, _ := o.Payload["lines"].([]any); o.Kind == "log.snippet" {
			for i := range lines {
				lines[i] = canary + " " + lines[i].(string)
				marked = true
			}
		}
		if msg, _ := o.Payload["message"].(string); o.Kind == "container.terminated" && o.Payload["reason"] == "Error" && msg != "" {
			o.Payload["message"] = canary + " " + msg
		}
	}
	return marked
}

// Every analyzer that quotes a log has to mark the quote. The recorded scenarios
// cover them all, so a new analyzer without the mark fails here.
func TestNoAnalyzerLeaksTheLog(t *testing.T) {
	records, _ := filepath.Glob("../../scenarios/*/record.jsonl")
	quoted, claims := map[string]bool{}, map[string]bool{}
	for _, path := range records {
		dir := filepath.Dir(path)
		inc, err := record.NewStore(dir).Load("record")
		if err != nil {
			t.Fatal(err)
		}
		if !withCanary(inc.Observations) {
			continue
		}
		res, err := newEngine(record.NewReplayCollector(inc.Observations)).Investigate(context.Background(), &api.InvestigationRequest{Target: model.ResourceRef{Kind: "pod", Name: "scenario"}})
		if err != nil {
			t.Fatal(err)
		}
		digest, err := json.Marshal(llm.BuildDigest(res, 100, 1000, 100))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(digest), canary) {
			t.Errorf("%s: the digest has a log line: %s", filepath.Base(dir), digest)
		}
		for _, f := range res.Findings { // the webhook sends the titles
			if strings.Contains(f.Title, canary) {
				t.Errorf("%s: finding title %q", filepath.Base(dir), f.Title)
			}
		}
		for _, h := range res.Hypotheses {
			analyzer, _, _ := strings.Cut(h.ID, ".")
			if strings.Contains(h.Claim, canary) {
				claims[analyzer] = true
			}
			for _, l := range h.Score.Lines {
				if strings.Contains(l.Label, canary) {
					quoted[analyzer] = true
				}
			}
		}
	}
	// Without these the test would prove nothing.
	for _, a := range []string{"crashloop", "job", "logcause", "netpolicy", "initblocked"} {
		if !quoted[a] {
			t.Errorf("no scenario makes %s quote a log line, only %v", a, quoted)
		}
	}
	for _, a := range []string{"crashloop", "probe"} {
		if !claims[a] {
			t.Errorf("no scenario makes the cause of %s quote a log line, only %v", a, claims)
		}
	}
}

func scanWithLog(t *testing.T, log string) *scan.Result {
	t.Helper()
	c := cluster(nil, crashing("a"))
	c.PrependReactor("get", "pods/log", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, &runtime.Unknown{Raw: []byte(log)}, nil
	})
	res, err := scan.Run(context.Background(), c, newEngine(k8scollect.New(c)), scan.Options{Namespace: "prod", Since: 30 * time.Minute})
	if err != nil || len(res.Items) != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	return res
}

func TestScanKeepsTheLogOutOfSlack(t *testing.T) {
	for log, want := range map[string]string{
		"ERROR: no account " + canary: "Application crash loop: container exits repeatedly (exit codes [1]) (",
		"started\nhello " + canary:    "Application crash loop: container exits repeatedly (exit codes [1]) (",
		`User "` + canary + `" cannot list resource "pods" in API group "" in the namespace "prod"`: "Missing permission: the API server denied a request of the application (RBAC) (",
	} {
		res := scanWithLog(t, log)
		var local bytes.Buffer
		res.Text(&local)
		if !strings.Contains(local.String(), canary) || !strings.Contains(slackText(res, true), canary) {
			t.Errorf("the terminal and --slack-logs quote the log: %s", local.String())
		}
		got := slackText(res, false)
		if strings.Contains(got, canary) || !strings.Contains(got, want) {
			t.Errorf("Slack gets %s", got)
		}
		if !strings.Contains(res.Items[0].Cause, canary) {
			t.Errorf("the copy for Slack changed the result: %q", res.Items[0].Cause)
		}
	}
}

// The names in a denied call of a ServiceAccount are Kubernetes names. They are
// the cause, so Slack gets them.
func TestSlackStillNamesTheMissingPermission(t *testing.T) {
	res := scanWithLog(t, `User "system:serviceaccount:prod:web" cannot list resource "pods" in API group "" in the namespace "prod"`)
	if got := slackText(res, false); !strings.Contains(got, "ServiceAccount prod/web may not list pods in namespace prod (RBAC)") {
		t.Error(got)
	}
}
