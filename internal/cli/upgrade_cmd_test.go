package cli

import (
	"context"
	"testing"

	"k8s.io/client-go/kubernetes/fake"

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
