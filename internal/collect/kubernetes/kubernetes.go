// Package kubernetes implements the Kubernetes collector: it reads the cluster
// through the caller's kubeconfig identity (never escalating) and normalizes
// state, events, container statuses, node conditions, and (optionally) log
// tails into Observations.
package kubernetes

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

// requestTimeout ends a request that nobody answers. The API server gives up on its
// own after 60 seconds, so a big list that is only slow still comes through.
const requestTimeout = 75 * time.Second

// Client builds a kubernetes.Interface and its rest.Config from the standard
// kubeconfig loading rules (KUBECONFIG env / ~/.kube/config), with an
// in-cluster fallback. kubeconfig and context are optional overrides ("" =
// defaults). The rest.Config lets callers build dynamic clients for CRDs.
func Client(kubeconfig, context string) (kubernetes.Interface, *rest.Config, error) {
	context, err := ResolveContext(kubeconfig, context)
	if err != nil {
		return nil, nil, err
	}
	var cfg *rest.Config
	if context == "" {
		// No kubeconfig at all: running inside a pod.
		if cfg, err = rest.InClusterConfig(); err != nil {
			return nil, nil, errors.New("no kubeconfig found, and this is not a pod in a cluster")
		}
	} else {
		raw, lerr := loadingRules(kubeconfig).Load()
		if lerr != nil {
			return nil, nil, lerr
		}
		// Not the deferred loader: it switches to the in-cluster config by itself.
		if cfg, err = clientcmd.NewNonInteractiveClientConfig(*raw, context, &clientcmd.ConfigOverrides{}, nil).ClientConfig(); err != nil {
			return nil, nil, fmt.Errorf("context %q: %w", context, err)
		}
	}
	// client-go allows 5 requests per second by default. An investigation is a
	// short burst of small reads, and a scan runs several of them.
	if cfg.QPS == 0 {
		cfg.QPS, cfg.Burst = 30, 60
	}
	if cfg.Timeout == 0 {
		cfg.Timeout = requestTimeout
	}
	// API deprecation notices are for developers. Printed between the report
	// and the prompt they look like errors.
	cfg.WarningHandler = rest.NoWarnings{}
	c, err := kubernetes.NewForConfig(cfg)
	return c, cfg, err
}

func loadingRules(kubeconfig string) *clientcmd.ClientConfigLoadingRules {
	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	if kubeconfig != "" {
		rules.ExplicitPath = kubeconfig
	}
	return rules
}

// ResolveContext returns the context to use: the given one, or the current one
// of the kubeconfig. It is empty only when there is no kubeconfig and nobody
// asked for one, so that a pod can use its own cluster. Whoever names a context
// or a file must never end up on another cluster.
func ResolveContext(kubeconfig, context string) (string, error) {
	raw, err := loadingRules(kubeconfig).Load()
	if err != nil {
		return "", fmt.Errorf("read kubeconfig: %w", err)
	}
	known := "it has none"
	if len(raw.Contexts) > 0 {
		known = "it has " + strings.Join(slices.Sorted(maps.Keys(raw.Contexts)), ", ")
	}
	name := context
	if name == "" {
		name = raw.CurrentContext
	}
	switch {
	case name != "" && raw.Contexts[name] != nil:
		return name, nil
	case context != "":
		return "", fmt.Errorf("context %q is not in the kubeconfig (%s)", context, known)
	case name != "":
		return "", fmt.Errorf("the current context %q is not in the kubeconfig (%s)", name, known)
	case len(raw.Contexts) > 0:
		return "", fmt.Errorf("the kubeconfig has no current context, choose one with --context (%s)", known)
	case kubeconfig != "" || os.Getenv(clientcmd.RecommendedConfigPathEnvVar) != "" || len(raw.Clusters) > 0:
		return "", errors.New("the kubeconfig is missing or has no contexts, check --kubeconfig and KUBECONFIG")
	}
	return "", nil
}

// ContextNamespace is the namespace a target without one should use: the
// namespace of the kubeconfig context, or "default" (kubectl's rule).
func ContextNamespace(kubeconfig, context string) string {
	overrides := &clientcmd.ConfigOverrides{}
	if context != "" {
		overrides.CurrentContext = context
	}
	cc := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(loadingRules(kubeconfig), overrides)
	if ns, _, err := cc.Namespace(); err == nil && ns != "" {
		return ns
	}
	return "default"
}

// ClusterUID is the UID of the namespace kube-system. Every cluster has its own,
// whatever its address is. It is empty when this account may not read it.
func ClusterUID(ctx context.Context, client kubernetes.Interface) string {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	ns, err := client.CoreV1().Namespaces().Get(ctx, metav1.NamespaceSystem, metav1.GetOptions{})
	if err != nil {
		return ""
	}
	return string(ns.UID)
}

// SharedAddress reports whether other clusters can be behind the same address: a
// tunnel, a local cluster or one that is told apart by its TLS
// name or its proxy.
func SharedAddress(cfg *rest.Config) bool {
	if cfg.ServerName != "" || cfg.Proxy != nil {
		return true
	}
	host := cfg.Host
	if u, err := url.Parse(host); err == nil && u.Host != "" {
		host = u.Hostname()
	} else if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return host == "localhost" || strings.HasSuffix(host, ".localhost") || ip != nil && (ip.IsLoopback() || ip.IsUnspecified())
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
