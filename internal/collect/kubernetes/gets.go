package kubernetes

import (
	"context"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/GlediLami/kubetective/internal/collect"
)

// Many pods share a node, a ReplicaSet and a Deployment. Each of them is read once, or
// the limit of the client for requests makes a workload with many pods slow. Nobody may
// change what these return.

func (c *run) node(ctx context.Context, name string) (*corev1.Node, error) {
	return collect.List(ctx, "node/"+name, func() (*corev1.Node, error) {
		return c.client.CoreV1().Nodes().Get(ctx, name, metav1.GetOptions{})
	})
}

func (c *run) replicaSet(ctx context.Context, ns, name string) (*appsv1.ReplicaSet, error) {
	return collect.List(ctx, "replicaset/"+ns+"/"+name, func() (*appsv1.ReplicaSet, error) {
		return c.client.AppsV1().ReplicaSets(ns).Get(ctx, name, metav1.GetOptions{})
	})
}

func (c *run) deployment(ctx context.Context, ns, name string) (*appsv1.Deployment, error) {
	return collect.List(ctx, "deployment/"+ns+"/"+name, func() (*appsv1.Deployment, error) {
		return c.client.AppsV1().Deployments(ns).Get(ctx, name, metav1.GetOptions{})
	})
}

func (c *run) endpoints(ctx context.Context, ns, name string) (*corev1.Endpoints, error) {
	return collect.List(ctx, "endpoints/"+ns+"/"+name, func() (*corev1.Endpoints, error) {
		return c.client.CoreV1().Endpoints(ns).Get(ctx, name, metav1.GetOptions{})
	})
}
