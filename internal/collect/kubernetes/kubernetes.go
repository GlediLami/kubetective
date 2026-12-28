// Package kubernetes implements the Kubernetes collector: it reads the cluster
// through the caller's kubeconfig identity (never escalating) and normalizes
// state, events, container statuses, node conditions, and (optionally) log
// tails into Observations.
package kubernetes

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

// Client builds a kubernetes.Interface and its rest.Config from the standard
// kubeconfig loading rules (KUBECONFIG env / ~/.kube/config), with an
// in-cluster fallback. kubeconfig and context are optional overrides ("" =
// defaults). The rest.Config lets callers build dynamic clients for CRDs.
func Client(kubeconfig, context string) (kubernetes.Interface, *rest.Config, error) {
	loadingRules := clientcmd.NewDefaultClientConfigLoadingRules()
	if kubeconfig != "" {
		loadingRules.ExplicitPath = kubeconfig
	}
	overrides := &clientcmd.ConfigOverrides{}
	if context != "" {
		overrides.CurrentContext = context
	}
	cc := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(loadingRules, overrides)
	cfg, err := cc.ClientConfig()
	if err != nil {
		// In-cluster fallback (running inside a pod).
		if cfg, icErr := rest.InClusterConfig(); icErr == nil {
			c, cErr := kubernetes.NewForConfig(cfg)
			return c, cfg, cErr
		}
		return nil, nil, err
	}
	// client-go allows 5 requests per second by default. An investigation is a
	// short burst of small reads, and a scan runs several of them.
	if cfg.QPS == 0 {
		cfg.QPS, cfg.Burst = 30, 60
	}
	// API deprecation notices are for developers. Printed between the report
	// and the prompt they look like errors.
	cfg.WarningHandler = rest.NoWarnings{}
	c, err := kubernetes.NewForConfig(cfg)
	return c, cfg, err
}

// ContextNamespace is the namespace a target without one should use: the
// namespace of the kubeconfig context, or "default" (kubectl's rule).
func ContextNamespace(kubeconfig, context string) string {
	loadingRules := clientcmd.NewDefaultClientConfigLoadingRules()
	if kubeconfig != "" {
		loadingRules.ExplicitPath = kubeconfig
	}
	overrides := &clientcmd.ConfigOverrides{}
	if context != "" {
		overrides.CurrentContext = context
	}
	cc := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(loadingRules, overrides)
	if ns, _, err := cc.Namespace(); err == nil && ns != "" {
		return ns
	}
	return "default"
}

// ClusterID anonymizes a cluster endpoint (server host from kubeconfig) into
// a stable identifier for incident memory scoping (multi-cluster v0.9). Same
// endpoint, same id; do not feed raw hostnames into records.
func ClusterID(cfg *rest.Config) string {
	if cfg == nil || cfg.Host == "" {
		return "unknown"
	}
	sum := sha256.Sum256([]byte(strings.ToLower(cfg.Host)))
	return "cluster-" + hex.EncodeToString(sum[:8])
}
