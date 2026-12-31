package cli

import (
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/GlediLami/kubetective/internal/model"
)

// The numbers of the LimitRange stand in the cause and in the next step, also in a scan.
func TestLimitRangeWithItsNumbers(t *testing.T) {
	const where = "the LimitRange of namespace prod ("
	for msg, want := range map[string]string{
		`pods "a" is forbidden: maximum memory usage per Container is 32Mi, but limit is 64Mi`:                                                                "maximum memory usage per Container is 32Mi, but limit is 64Mi",
		`pods "a" is forbidden: [maximum memory usage per Container is 32Mi, but limit is 64Mi, minimum cpu usage per Container is 100m, but request is 50m]`: "maximum memory usage per Container is 32Mi, but limit is 64Mi and minimum cpu usage per Container is 100m, but request is 50m",
		`pods "a" is forbidden: maximum cpu usage per Pod is 1.  No limit is specified`:                                                                       "maximum cpu usage per Pod is 1, and no limit is specified",
		`pods "a" is forbidden: cpu max limit to request ratio per Container is 2, but provided ratio is 4.000000`:                                            "cpu max limit to request ratio per Container is 2, but provided ratio is 4.000000",
	} {
		c := fake.NewSimpleClientset(blockedDeployment(msg))
		res := diagnose(t, c, "deployment", "api")
		wantTop(t, res, model.CatCreateBlocked, "the pod is outside the LimitRange of the namespace: "+want)
		if a := topAction(res); !strings.Contains(a, where+want+")") || !strings.Contains(a, "kubectl describe limitranges -n prod") {
			t.Errorf("next: %s", a)
		}
		if res.Who.Side != model.SideSetup || strings.Contains(res.Who.Reason, "usage per") {
			t.Errorf("who: %+v", res.Who)
		}
		if _, text := scanOf(t, c, nil); !strings.Contains(strings.Join(strings.Fields(text), " "), where+want+")") {
			t.Errorf("%s", text)
		}
	}
	// Another refusal says nothing about a LimitRange of its own.
	res := diagnose(t, fake.NewSimpleClientset(blockedDeployment(quotaMsg)), "deployment", "api")
	if a := topAction(res); strings.Contains(a, "LimitRange of") {
		t.Errorf("next: %s", a)
	}
}

// A limit that comes from a default is one the workload can set itself.
func TestLimitRangeAndADefault(t *testing.T) {
	for own, want := range map[string]string{
		"":     "set an own memory limit in deployment/api that fits the LimitRange of namespace prod (maximum memory usage per Container is 32Mi, but limit is 64Mi), or change its default",
		"64Mi": "make the pods of deployment/api fit the LimitRange of namespace prod (maximum memory usage per Container is 32Mi, but limit is 64Mi), or change it",
	} {
		d := blockedDeployment(`pods "a" is forbidden: maximum memory usage per Container is 32Mi, but limit is 64Mi`)
		c := corev1.Container{Name: "app"}
		if own != "" {
			c.Resources.Limits = amount(corev1.ResourceMemory, own)
		}
		d.Spec.Template.Spec.Containers = []corev1.Container{c}
		if a := topAction(diagnose(t, fake.NewSimpleClientset(d), "deployment", "api")); !strings.HasPrefix(a, want) {
			t.Errorf("own %q: %s", own, a)
		}
	}
}
