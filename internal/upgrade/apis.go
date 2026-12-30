package upgrade

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"regexp"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/GlediLami/kubetective/internal/analyze/nodeunusable"
	"github.com/GlediLami/kubetective/internal/model"
)

const deprecatedMetric = "apiserver_requested_deprecated_apis{"

// APIMetrics opens /metrics of the API server. The role in deploy/ does not allow
// it, because it is no object that a role can name one by one.
func APIMetrics(client kubernetes.Interface) func(context.Context) (io.ReadCloser, error) {
	c, ok := client.Discovery().RESTClient().(*rest.RESTClient)
	if !ok || c == nil {
		return nil
	}
	return func(ctx context.Context) (io.ReadCloser, error) {
		return c.Get().AbsPath("/metrics").Stream(ctx)
	}
}

// checkAPIs reports API versions that will go and that somebody still asks for.
func (c *check) checkAPIs(ctx context.Context) {
	const missing = "deprecated API versions that are still used"
	if c.Metrics == nil {
		c.res.Unchecked = append(c.res.Unchecked, Gap{Resource: "metrics of the API server", Reason: "they were not read", Missing: missing})
		c.hints(ctx)
		return
	}
	r, err := c.Metrics(ctx)
	if err == nil {
		err = c.readMetrics(r)
		_ = r.Close()
	}
	if err != nil {
		c.gap("metrics of the API server", missing, "", err)
		c.hints(ctx)
		return
	}
	// The metric has no names, and each API server counts for itself.
	c.res.NotCovered = append(c.res.NotCovered, "deprecated API versions that nobody asked for since the start of the API server that answered")
}

var labelRE = regexp.MustCompile(`(\w+)="((?:[^"\\]|\\.)*)"`)

func (c *check) readMetrics(r io.Reader) error {
	s := bufio.NewScanner(r)
	s.Buffer(make([]byte, 64<<10), 4<<20)
	for s.Scan() {
		line := s.Text()
		if !strings.HasPrefix(line, deprecatedMetric) || strings.HasSuffix(line, " 0") {
			continue
		}
		l := map[string]string{}
		for _, m := range labelRE.FindAllStringSubmatch(line, -1) {
			l[m[1]] = m[2]
		}
		name := l["version"]
		if l["group"] != "" {
			name = l["group"] + "/" + name
		}
		f := Finding{Kind: "deprecated-api", Level: Note, Target: model.ResourceRef{Kind: "api", Name: name + " " + l["resource"]},
			Text:  fmt.Sprintf("Somebody asked for %s in the deprecated version %s since the API server started", l["resource"], name),
			Who:   unclear("The metric does not say which client asks."),
			Next:  "find the client in the audit log (annotation k8s.io/deprecated), and move it to the newer version",
			Check: "kubectl get --raw /metrics | grep apiserver_requested_deprecated_apis"}
		gone := l["removed_release"]
		if name+" "+l["resource"] == "v1 endpoints" && gone == "" {
			// Every cluster since 1.33 has it, and the metric cannot tell who else asks.
			f.Text = "The version v1 of endpoints is deprecated, and Kubernetes itself asks for endpoints in it. No release removes it"
			f.Who = unclear("The metric does not say whether another client asks too.")
			f.Next = "nothing to do for this upgrade"
		}
		if gone != "" {
			f.Text += ". Kubernetes " + gone + " removes it"
			if m, ok := nodeunusable.Minor(gone); ok && c.to > 0 && m <= c.to {
				f.Level = Hurts
				f.Text += ", so this client fails after the upgrade"
			}
		}
		c.add(f, "", nil)
	}
	return s.Err()
}

// removed says in which 1.x a version of a built-in kind goes.
var removed = map[string]int{"policy/v1beta1": 25, "autoscaling/v2beta1": 25, "autoscaling/v2beta2": 26, "batch/v1beta1": 25}

// hints reads which version a client used for its last write. That does not say
// what the client uses today. On a cluster where all of them are gone already
// nothing is read.
func (c *check) hints(ctx context.Context) {
	last := 0
	for _, m := range removed {
		last = max(last, m)
	}
	if c.server == 0 || c.server >= last {
		return
	}
	for _, b := range c.budgets {
		c.hint("pdb", &b.ObjectMeta)
	}
	if l, err := c.client.AutoscalingV2().HorizontalPodAutoscalers("").List(ctx, metav1.ListOptions{}); err == nil {
		for i := range l.Items {
			c.hint("hpa", &l.Items[i].ObjectMeta)
		}
	} else {
		c.gap("horizontalpodautoscalers", "hints about old API versions", "", err)
	}
	if l, err := c.client.BatchV1().CronJobs("").List(ctx, metav1.ListOptions{}); err == nil {
		for i := range l.Items {
			c.hint("cronjob", &l.Items[i].ObjectMeta)
		}
	} else {
		c.gap("cronjobs", "hints about old API versions", "", err)
	}
}

func (c *check) hint(kind string, m *metav1.ObjectMeta) {
	for _, f := range m.ManagedFields {
		gone := removed[f.APIVersion]
		if gone <= c.server || f.Time == nil {
			continue
		}
		ref := model.ResourceRef{Kind: kind, Namespace: m.Namespace, Name: m.Name}
		c.add(Finding{Kind: "deprecated-api-hint", Level: Note, Target: ref, Who: unclear("The client can use a newer version by now."),
			Text: fmt.Sprintf("A hint: the client %q wrote %s in version %s on %s, and Kubernetes 1.%d removes that version", f.Manager, ref, f.APIVersion, f.Time.UTC().Format("2006-01-02"), gone),
			Next: "check the apiVersion in its manifest", Check: kubectl("get "+kind+" %s -n %s --show-managed-fields -o yaml", m.Name, m.Namespace)}, "", nil)
	}
}
