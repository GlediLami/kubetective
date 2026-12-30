package kubernetes

import (
	"context"
	"regexp"
	"slices"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/GlediLami/kubetective/internal/collect"
	"github.com/GlediLami/kubetective/internal/model"
)

// A claim can wait for a program that makes its volume. The event names that program
// and not where it runs, so it is searched by its name.

var externalRE = regexp.MustCompile(`external provisioner ['"]([^'"]+)['"]`)

// provisionerOf is the program that has to make the volume of a claim, or "".
func provisionerOf(pvc *corev1.PersistentVolumeClaim, events []model.Observation) string {
	for _, k := range []string{"volume.kubernetes.io/storage-provisioner", "volume.beta.kubernetes.io/storage-provisioner"} {
		if v := pvc.Annotations[k]; v != "" {
			return v
		}
	}
	for _, e := range events {
		msg, _ := e.Payload["message"].(string)
		if m := externalRE.FindStringSubmatch(msg); m != nil {
			return m[1]
		}
	}
	return ""
}

// allDeployments lists the Deployments of the cluster once per collection.
func (c *run) allDeployments(ctx context.Context) ([]appsv1.Deployment, error) {
	if !c.deploymentsRead {
		c.deploymentsRead = true
		list, err := collect.List(ctx, "deployments/", func() (*appsv1.DeploymentList, error) {
			return c.client.AppsV1().Deployments("").List(ctx, metav1.ListOptions{Limit: podListCap})
		})
		if c.deploymentsErr = err; err == nil {
			c.deployments = list.Items
		}
	}
	return c.deployments, c.deploymentsErr
}

// recordProvisioner notes what runs the provisioner and whether that works. When one of
// several candidates works, it is not down.
func (c *run) recordProvisioner(ctx context.Context, name string, payload map[string]any) {
	if name == "" || strings.HasPrefix(name, "kubernetes.io/") {
		return // a part of Kubernetes itself, or nobody
	}
	payload["provisioner"] = name
	list, err := c.allDeployments(ctx)
	if err != nil {
		c.unreadFor(err, "deployments", "", "whether the provisioner of a volume runs", needTrouble)
		return
	}
	var named, similar []*appsv1.Deployment
	for i := range list {
		d := &list[i]
		if setsProvisioner(d, name) {
			named = append(named, d)
		} else if looksLike(d.Name, name) {
			similar = append(similar, d)
		}
	}
	if len(named) == 0 {
		named = similar
	}
	if len(named) == 0 {
		return
	}
	d := named[0]
	if i := slices.IndexFunc(named, func(d *appsv1.Deployment) bool { return d.Status.AvailableReplicas > 0 }); i >= 0 {
		d = named[i]
	} else {
		payload["provisioner_problem"] = c.deploymentProblem(ctx, d)
	}
	payload["provisioner_workload"] = model.ResourceRef{Kind: "deployment", Namespace: d.Namespace, Name: d.Name}.String()
}

// setsProvisioner reports a program that is started with the name of the provisioner.
func setsProvisioner(d *appsv1.Deployment, name string) bool {
	for _, ctr := range d.Spec.Template.Spec.Containers {
		for _, a := range append(slices.Clone(ctr.Command), ctr.Args...) {
			if _, v, _ := strings.Cut(a, "="); a == name || v == name {
				return true
			}
		}
		if slices.ContainsFunc(ctr.Env, func(e corev1.EnvVar) bool { return e.Value == name }) {
			return true
		}
	}
	return false
}

// commonParts say nothing about which provisioner it is.
var commonParts = []string{"csi", "com", "io", "org", "net", "k8s", "driver", "storage", "cloud", "provisioner", "cluster", "local", "aws", "gke", "azure"}

// looksLike compares the name of a Deployment with the one of a provisioner:
// rancher.io/local-path and local-path-provisioner, or ebs.csi.aws.com and
// ebs-csi-controller.
func looksLike(deployment, name string) bool {
	if !strings.Contains(deployment, "csi") && !strings.Contains(deployment, "provisioner") {
		return false
	}
	if _, tail, ok := strings.Cut(name, "/"); ok {
		return len(tail) > 2 && strings.Contains(deployment, tail)
	}
	for _, p := range strings.Split(name, ".") {
		if len(p) > 1 && !slices.Contains(commonParts, p) && slices.ContainsFunc(strings.Split(deployment, "-"), func(w string) bool { return w == p || len(p) > 3 && strings.Contains(w, p) }) {
			return true
		}
	}
	return false
}

// deploymentProblem says why none of its pods is available.
func (c *run) deploymentProblem(ctx context.Context, d *appsv1.Deployment) string {
	if d.Spec.Replicas != nil && *d.Spec.Replicas == 0 {
		return "scaled to 0"
	}
	problem := "no pod is available"
	pods, _ := c.listPods(ctx, d.Namespace)
	for i := range pods {
		if labelsMatch(d.Spec.Template.Labels, pods[i].Labels) {
			if r := PodProblem(&pods[i]); r != "" {
				problem = r
			}
		}
	}
	return problem
}
