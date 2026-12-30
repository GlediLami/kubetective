package kubernetes

import (
	"context"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/GlediLami/kubetective/internal/collect"
	"github.com/GlediLami/kubetective/internal/model"
)

// certManager is the API group of cert-manager.
const certManager = "cert-manager.io"

var (
	issuerGVR             = schema.GroupVersionResource{Group: certManager, Version: "v1", Resource: "issuers"}
	clusterIssuerGVR      = schema.GroupVersionResource{Group: certManager, Version: "v1", Resource: "clusterissuers"}
	certificateRequestGVR = schema.GroupVersionResource{Group: certManager, Version: "v1", Resource: "certificaterequests"}
)

// issuance adds to the state of a Certificate why it gets no new one: its issuer,
// and what the newest request says. Call it only for one that needs a look.
func (c *run) issuance(ctx context.Context, u *unstructured.Unstructured, p map[string]any) {
	if c.dyn == nil {
		return
	}
	c.issuerOf(ctx, u, p)
	c.newestRequest(ctx, u, p)
	// cert-manager looked for the issuer too, and its request says what it found.
	said, _ := p["request_message"].(string)
	if p["issuer_state"] == "unread" && strings.HasPrefix(said, "Referenced ") && strings.Contains(said, " not found: ") {
		p["issuer_state"] = "missing"
	}
}

func (c *run) issuerOf(ctx context.Context, u *unstructured.Unstructured, p map[string]any) {
	name, kind := nested(u.Object, "spec", "issuerRef", "name"), nested(u.Object, "spec", "issuerRef", "kind")
	group := nested(u.Object, "spec", "issuerRef", "group")
	if name == "" || group != "" && group != certManager {
		return // the issuer of another project has its own kind and status
	}
	ref, gvr := model.ResourceRef{Kind: "issuer", Namespace: u.GetNamespace(), Name: name}, issuerGVR
	if kind == "ClusterIssuer" {
		ref, gvr = model.ResourceRef{Kind: "clusterissuer", Name: name}, clusterIssuerGVR
	}
	p["issuer"] = ref.String()
	issuer, err := collect.List(ctx, gvr.String()+"/"+ref.String(), func() (*unstructured.Unstructured, error) {
		return c.dyn.Resource(gvr).Namespace(ref.Namespace).Get(ctx, name, metav1.GetOptions{})
	})
	switch {
	case apierrors.IsNotFound(err):
		p["issuer_state"] = "missing"
		return
	case err != nil:
		p["issuer_state"] = "unread"
		c.unread(err, gvr.Resource, ref.Namespace)
		return
	}
	p["issuer_state"] = "unknown"
	for _, cond := range conditions(issuer.Object, "status", "conditions") {
		if cond["type"] != "Ready" {
			continue
		}
		switch cond["status"] {
		case "True":
			p["issuer_state"] = "ready"
		case "False":
			p["issuer_state"], p["issuer_message"] = "not-ready", cond["message"]
		}
	}
}

// newestRequest finds the CertificateRequest that cert-manager made last for the
// Certificate. A request from before the last issue says nothing about now.
func (c *run) newestRequest(ctx context.Context, u *unstructured.Unstructured, p map[string]any) {
	if nested(u.Object, "spec", "issuerRef", "name") == "" {
		return
	}
	list, _ := c.custom(ctx, certificateRequestGVR, u.GetNamespace())
	var newest *unstructured.Unstructured
	for i := range list {
		r := &list[i]
		if r.GetAnnotations()["cert-manager.io/certificate-name"] != u.GetName() {
			continue
		}
		if newest == nil || r.GetCreationTimestamp().After(newest.GetCreationTimestamp().Time) {
			newest = r
		}
	}
	if newest == nil {
		return
	}
	if from, err := time.Parse(time.RFC3339, nested(u.Object, "status", "notBefore")); err == nil && newest.GetCreationTimestamp().Time.Before(from) {
		return
	}
	for _, cond := range conditions(newest.Object, "status", "conditions") {
		message, _ := cond["message"].(string)
		switch {
		case message == "":
		case cond["type"] == "Denied" && cond["status"] == "True", cond["type"] == "InvalidRequest" && cond["status"] == "True",
			cond["type"] == "Ready" && cond["status"] == "False":
			p["request_message"] = strings.TrimSpace(message)
		}
	}
}
