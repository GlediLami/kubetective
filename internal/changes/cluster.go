package changes

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	admissionv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	netv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/collect/gitops"
	"github.com/GlediLami/kubetective/internal/scan"
)

// events are the ones that tell about a change.
type events struct {
	scaled   map[string][]scaling // by Deployment
	rescaled map[string][]heardOf // by autoscaler
	nodes    []heardOf
	lost     map[string][]lost     // by kind/namespace/name
	last     map[string]time.Time  // the last event of each object that can be gone
	auto     map[string]bool       // kind/namespace/name of what an autoscaler scales
	there    map[string]*workloads // what exists of each kind
}

// heardOf is one time at which an event happened.
type heardOf struct {
	name, reason, message string
	at                    time.Time
}

var nodeEvents = map[string]string{
	"NodeNotSchedulable": "cordoned, so no new pods go there",
	"NodeSchedulable":    "open for pods again",
	"RemovingNode":       "left the cluster",
	"Rebooted":           "restarted. The kubelet reports a new boot",
}

func (r *run) events(ctx context.Context) *events {
	ev := &events{scaled: map[string][]scaling{}, rescaled: map[string][]heardOf{}, lost: map[string][]lost{}, last: map[string]time.Time{}, auto: map[string]bool{}, there: map[string]*workloads{}}
	r.eachOr(ctx, "events", func(ctx context.Context, o metav1.ListOptions) (runtime.Object, error) {
		return r.client.CoreV1().Events(r.opt.Namespace).List(ctx, o)
	}, func(o runtime.Object) {
		e := o.(*corev1.Event)
		message, times, more := told(e)
		on := e.InvolvedObject
		k := key(on.Namespace, on.Name)
		if on.Kind == "Deployment" && e.Reason == "ScalingReplicaSet" {
			// Also outside of the window: it dates a rollback.
			for _, at := range times {
				if s, ok := scalingOf(message, at); ok {
					ev.scaled[k] = append(ev.scaled[k], s)
				}
			}
			ev.lose("deployment/"+k, more)
		}
		for _, at := range times {
			h := heardOf{on.Name, e.Reason, message, at}
			switch {
			case !r.in(at):
			case on.Kind == "Node" && nodeEvents[e.Reason] != "":
				ev.nodes = append(ev.nodes, h)
			case on.Kind == "HorizontalPodAutoscaler" && e.Reason == "SuccessfulRescale":
				ev.rescaled[k] = append(ev.rescaled[k], h)
			}
		}
		switch {
		case on.Kind == "Node" && nodeEvents[e.Reason] != "":
			ev.lose("node/"+on.Name, more)
		case on.Kind == "HorizontalPodAutoscaler" && e.Reason == "SuccessfulRescale":
			ev.lose("hpa/"+k, more)
		}
		at := times[0] // the last one
		if !r.in(at) {
			return
		}
		switch on.Kind {
		case "Deployment", "StatefulSet", "DaemonSet", "HorizontalPodAutoscaler":
			id := strings.ToLower(on.Kind) + " " + k
			if at.After(ev.last[id]) {
				ev.last[id] = at
			}
		}
	})
	return ev
}

func (ev *events) lose(object string, l lost) {
	if l.n > 0 {
		ev.lost[object] = append(ev.lost[object], l)
	}
}

// gone lists workloads that events name and that do not exist any more. When they
// were deleted is not known, only that it was after the last event.
func (r *run) gone(deps *workloads, ev *events) {
	for id, at := range ev.last {
		kind, k, _ := strings.Cut(id, " ")
		w := ev.there[kind]
		if w == nil || !w.complete || w.seen[k] {
			continue
		}
		if kind == "horizontalpodautoscaler" {
			kind = "hpa"
		}
		r.add(Change{At: at, Kind: KindWorkload, Object: kind + "/" + k, Text: "deleted. The time is that of its last event, so it was then or later", Source: FromEvent, Hint: true})
	}
}

func (r *run) nodes(ctx context.Context, ev *events) {
	there := map[string]bool{}
	all := r.eachOr(ctx, "nodes", func(ctx context.Context, o metav1.ListOptions) (runtime.Object, error) {
		return r.client.CoreV1().Nodes().List(ctx, o)
	}, func(o runtime.Object) {
		n := o.(*corev1.Node)
		there[n.Name] = true
		r.add(Change{At: n.CreationTimestamp.Time, Kind: KindNode, Object: "node/" + n.Name, Text: "joined the cluster", Source: FromCreation})
		for _, t := range n.Spec.Taints {
			if t.Key != corev1.TaintNodeUnschedulable || t.TimeAdded == nil {
				continue
			}
			named := slices.ContainsFunc(ev.nodes, func(e heardOf) bool {
				return e.reason == "NodeNotSchedulable" && e.name == n.Name && e.at.Sub(t.TimeAdded.Time).Abs() < time.Minute
			})
			if !named {
				r.add(Change{At: t.TimeAdded.Time, Kind: KindNode, Object: "node/" + n.Name, Text: nodeEvents["NodeNotSchedulable"], Source: FromStatus})
			}
		}
	})
	for _, e := range ev.nodes {
		c := Change{At: e.at, Kind: KindNode, Object: "node/" + e.name, Text: nodeEvents[e.reason], Source: FromEvent}
		if e.reason == "RemovingNode" && all && there[e.name] {
			c.Text += ", and a node with this name is there again"
		}
		r.add(c)
	}
}

// policies are the rules of a namespace that can stop a workload.
func (r *run) policies(ctx context.Context) {
	r.eachOr(ctx, "networkpolicies", func(ctx context.Context, o metav1.ListOptions) (runtime.Object, error) {
		return r.client.NetworkingV1().NetworkPolicies(r.opt.Namespace).List(ctx, o)
	}, func(o runtime.Object) { r.object(KindPolicy, "networkpolicy", o.(*netv1.NetworkPolicy), "") })
	r.eachOr(ctx, "resourcequotas", func(ctx context.Context, o metav1.ListOptions) (runtime.Object, error) {
		return r.client.CoreV1().ResourceQuotas(r.opt.Namespace).List(ctx, o)
	}, func(o runtime.Object) { r.object(KindPolicy, "resourcequota", o.(*corev1.ResourceQuota), "") })
}

var crdGVR = schema.GroupVersionResource{Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions"}

// clusterPolicies are webhooks and definitions, which belong to no namespace.
func (r *run) clusterPolicies(ctx context.Context) {
	admission := r.client.AdmissionregistrationV1()
	r.eachOr(ctx, "validatingwebhookconfigurations", func(ctx context.Context, o metav1.ListOptions) (runtime.Object, error) {
		return admission.ValidatingWebhookConfigurations().List(ctx, o)
	}, func(o runtime.Object) {
		r.object(KindPolicy, "validatingwebhookconfiguration", o.(*admissionv1.ValidatingWebhookConfiguration), "")
	})
	r.eachOr(ctx, "mutatingwebhookconfigurations", func(ctx context.Context, o metav1.ListOptions) (runtime.Object, error) {
		return admission.MutatingWebhookConfigurations().List(ctx, o)
	}, func(o runtime.Object) {
		r.object(KindPolicy, "mutatingwebhookconfiguration", o.(*admissionv1.MutatingWebhookConfiguration), "")
	})
	if r.opt.Dynamic == nil {
		r.uncheck("customresourcedefinitions")
		return
	}
	// A definition can have hundreds of kilobytes.
	r.eachOr(ctx, "customresourcedefinitions", func(ctx context.Context, o metav1.ListOptions) (runtime.Object, error) {
		o.Limit = min(o.Limit, 50)
		return r.opt.Dynamic.Resource(crdGVR).List(ctx, o)
	}, func(o runtime.Object) {
		r.object(KindCRD, "customresourcedefinition", o.(*unstructured.Unstructured), "")
	})
}

// syncs are the deploys of Flux and Argo CD.
func (r *run) syncs(ctx context.Context) {
	if r.opt.Dynamic == nil {
		r.uncheck("Flux and Argo CD")
		return
	}
	serves, missed, err := scan.Serves(r.client)
	if err != nil {
		r.uncheck("Flux and Argo CD")
		return
	}
	for _, m := range missed {
		r.uncheck(m)
	}
	list, missed, err := gitops.Deploys(ctx, r.opt.Dynamic, serves, r.opt.Namespace, r.from, r.to)
	if err != nil && !apierrors.IsNotFound(err) {
		return // the time ran out, and List says so
	}
	for _, m := range missed {
		r.uncheck(m)
	}
	for _, d := range list {
		text := "synced"
		if d.Ref.Kind == "helmrelease" {
			text = "released"
		}
		switch {
		case d.Revision == "":
			text += ", and the revision is not certain"
		case d.Ref.Kind == "helmrelease":
			text += " chart version " + d.Revision
		default:
			text += " revision " + analyze.ShortRevision(d.Revision)
		}
		if d.ByHand {
			text += ", started by hand"
		}
		if d.Status != "" && d.Status != "deployed" && d.Status != "superseded" {
			text += fmt.Sprintf(" (%s)", d.Status)
		}
		r.add(Change{At: d.Finished, Kind: KindSync, Object: d.Ref.String(), Text: text, Source: FromStatus})
	}
}
