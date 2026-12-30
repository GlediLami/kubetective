package cli

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"k8s.io/client-go/kubernetes/fake"

	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/server"
	"github.com/GlediLami/kubetective/internal/upgrade"
)

// A pipeline must not read "could not look" as "all is well".
func TestUpgradeExitCodes(t *testing.T) {
	for name, tc := range map[string]struct {
		res   *upgrade.Result
		level upgrade.Level
		want  int
	}{
		"no flag":                   {&upgrade.Result{Findings: []upgrade.Finding{{Level: upgrade.Blocks}}}, "", 0},
		"blocks":                    {&upgrade.Result{Findings: []upgrade.Finding{{Level: upgrade.Blocks}}}, upgrade.Blocks, 2},
		"hurts is below blocks":     {&upgrade.Result{Findings: []upgrade.Finding{{Level: upgrade.Hurts}}}, upgrade.Blocks, 0},
		"hurts":                     {&upgrade.Result{Findings: []upgrade.Finding{{Level: upgrade.Hurts}}}, upgrade.Hurts, 2},
		"a note is never a failure": {&upgrade.Result{Findings: []upgrade.Finding{{Level: upgrade.Note}}}, upgrade.Hurts, 0},
	} {
		got := 0
		if e, ok := upgradeExit(tc.res, tc.level).(*exitError); ok {
			got = e.code
		}
		if got != tc.want {
			t.Errorf("%s: exit %d, want %d", name, got, tc.want)
		}
	}
}

func TestUpgradeCheckArguments(t *testing.T) {
	for _, args := range [][]string{{"deployment/web"}, {"worker-1"}, {"node/"}, {"--exit-code=high"}, {"--format=xml"}, {"node/a", "node/b"}} {
		cmd := newUpgradeCheckCmd()
		cmd.SilenceUsage, cmd.SilenceErrors = true, true
		cmd.SetArgs(append(args, "--kubeconfig", "/does/not/exist"))
		err := cmd.Execute()
		if _, late := err.(*exitError); err == nil || late {
			t.Errorf("%v: %v, want wrong usage", args, err)
		}
	}
	if upgrade.APIMetrics(fake.NewSimpleClientset()) != nil {
		t.Error("a client without a connection has no metrics")
	}
	if _, err := upgradeChecker(fake.NewSimpleClientset())(context.Background(), server.UpgradeRequest{Node: "a"}); err == nil {
		t.Error("a node that does not exist is no error")
	}
}

// A command without the context asks another cluster. What leaves the machine keeps
// the plain command.
func TestUpgradeCommandsReachTheCluster(t *testing.T) {
	twoClusters(t) // the current context is prod
	res := &upgrade.Result{Findings: []upgrade.Finding{
		{Kind: "node-not-ready", Level: upgrade.Blocks, Target: model.ResourceRef{Kind: "node", Name: "a"}, Who: &model.Who{Side: model.SidePlatform},
			Next: "repair the node first: kubetective investigate node/a", Check: "kubectl get node a"},
		{Kind: "no-controller", Level: upgrade.Hurts, Target: model.ResourceRef{Kind: "pod", Namespace: "prod", Name: "x"}, Who: &model.Who{Side: model.SideWorkload},
			Text: "kubectl drain stops at it", Next: "repair the pods first: kubetective scan -n prod", Check: "kubectl get --raw /metrics"}}}
	show := func(kubeCtx, format string) string {
		choice, err := chooseCluster("", kubeCtx)
		if err != nil {
			t.Fatal(err)
		}
		var b bytes.Buffer
		if err := renderUpgrade(&b, format, choice, res); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	for _, want := range []string{"kubetective investigate --context staging node/a", "kubectl --context staging get node a", "kubetective scan --context staging -n prod", "kubectl --context staging get --raw /metrics", " kubectl drain stops at it"} {
		if out := show("staging", "text"); !strings.Contains(out, want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}
	for _, out := range []string{show("prod", "text"), show("staging", "json"), show("staging", "markdown")} {
		if strings.Contains(out, "--context") {
			t.Errorf("a context in\n%s", out)
		}
	}
	staging, _ := chooseCluster("", "staging")
	for plain, want := range map[string]string{
		"kubetective upgrade-check node/a": "kubetective upgrade-check --context staging node/a",
		"kubectl uncordon a":               "kubectl --context staging uncordon a",
		"kubectl top pods -A":              "kubectl --context staging top pods -A",
	} {
		if got := staging.inCommands(plain); got != want {
			t.Errorf("%q, want %q", got, want)
		}
	}
}
