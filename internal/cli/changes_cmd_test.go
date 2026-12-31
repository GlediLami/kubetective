package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynfake "k8s.io/client-go/dynamic/fake"

	"github.com/GlediLami/kubetective/internal/changes"
	k8scollect "github.com/GlediLami/kubetective/internal/collect/kubernetes"
)

func TestChangesCommand(t *testing.T) {
	isolateAlertEnv(t)
	kubeconfig := apiServer(t, healthy("shop"))
	run := func(args ...string) (string, error) {
		var out bytes.Buffer
		cmd := newChangesCmd()
		cmd.SilenceUsage = true
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs(append([]string{"--kubeconfig", kubeconfig}, args...))
		err := cmd.Execute()
		return out.String(), err
	}
	out, err := run("-n", "prod", "--since=2h")
	if err != nil || !strings.Contains(out, "1 change(s) in namespace prod") || !strings.Contains(out, "deployment/prod/shop\n             created\n") || !strings.Contains(out, "This is a list and no verdict.") {
		t.Errorf("%v\n%s", err, out)
	}
	var res changes.Result
	out, err = run("-n", "prod", "--format=json")
	if jerr := json.Unmarshal([]byte(out), &res); err != nil || jerr != nil || res.Total != 1 || res.Changes[0].Kind != changes.KindWorkload {
		t.Errorf("%v %v\n%s", err, jerr, out)
	}
	for _, bad := range [][]string{{"--since=-1h"}, {"--around=soon"}, {"--limit=0x"}, {"--limit=501"}, {"--format=yaml"}, {"--page=x"}, {"--slack"}, {"--slack", "--limit=100"}, {"--page=x", "--since=1h"}} {
		if _, err := run(bad...); err == nil {
			t.Errorf("%v is fine", bad)
		}
	}
}

// What the list reads is in the roles too, because Reads is.
func TestReadsOfChangesAreOnTheList(t *testing.T) {
	c := cluster(nil, healthy("shop"))
	c.Resources = append(c.Resources, &metav1.APIResourceList{GroupVersion: "argoproj.io/v1alpha1", APIResources: []metav1.APIResource{{Name: "applications", Kind: "Application", Namespaced: true, Verbs: metav1.Verbs{"list"}}}})
	ext := dynfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		{Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions"}: "CustomResourceDefinitionList",
		{Group: "argoproj.io", Version: "v1alpha1", Resource: "applications"}:                 "ApplicationList",
	})
	if _, err := changes.List(context.Background(), c, changes.Options{Dynamic: ext, Since: time.Hour}); err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, a := range append(c.Actions(), ext.Actions()...) {
		r := a.GetResource().Resource
		if r == "resource" || r == "group" {
			continue // discovery
		}
		seen++
		if !slices.ContainsFunc(k8scollect.Reads, func(x k8scollect.Read) bool {
			return x.Resource == r && x.Group == a.GetResource().Group && slices.Contains(x.Verbs, a.GetVerb())
		}) {
			t.Errorf("%s %s is read and not on the list", a.GetVerb(), r)
		}
	}
	if seen < 13 {
		t.Errorf("only %d reads, so this test does not cover them", seen)
	}
}
