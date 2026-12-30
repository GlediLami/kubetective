package kubernetes

import (
	"context"
	"errors"
	"fmt"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/GlediLami/kubetective/internal/collect"
	"github.com/GlediLami/kubetective/internal/model"
)

// DefaultCertPercent is how much of its life a certificate has left when it
// counts as urgent.
const DefaultCertPercent = 10

// WithCertPercent sets DefaultCertPercent for this collector. 0 keeps it.
func (c *Collector) WithCertPercent(n int) *Collector {
	c.certPercent = n
	return c
}

// CertPercent returns what WithCertPercent set.
func (c *Collector) CertPercent() int { return c.certPercent }

// certificateState reads the status that cert-manager writes. The times are in
// the status, so the Secret with the certificate is not needed.
// https://cert-manager.io/docs/reference/api-docs/#cert-manager.io/v1.CertificateStatus
func (c *run) certificateState(u *unstructured.Unstructured, p map[string]any) model.Observation {
	p["age_seconds"], p["ready"] = secondsSince(u.GetCreationTimestamp().Time, c.now), false
	for _, cond := range conditions(u.Object, "status", "conditions") {
		switch cond["type"] {
		case "Ready":
			p["ready"], p["reason"], p["message"] = cond["status"] == "True", cond["reason"], cond["message"]
		case "Issuing":
			if cond["status"] != "True" && cond["message"] != "" {
				p["issue_message"] = cond["message"]
			}
		}
	}
	if n, ok, _ := unstructured.NestedInt64(u.Object, "status", "failedIssuanceAttempts"); ok && n > 0 {
		p["failed_attempts"] = n
	}
	if c.certPercent > 0 {
		p["warn_percent"] = int64(c.certPercent)
	}
	ts := u.GetCreationTimestamp().Time
	at := func(field string) (time.Time, bool) {
		t, err := time.Parse(time.RFC3339, nested(u.Object, "status", field))
		return t, err == nil
	}
	if until, ok := at("notAfter"); ok {
		p["not_after"], p["seconds_left"] = nested(u.Object, "status", "notAfter"), int64(until.Sub(c.now).Seconds())
		if until.Before(c.now) {
			ts = until
		}
		if from, ok := at("notBefore"); ok && until.After(from) {
			p["life_seconds"] = int64(until.Sub(from).Seconds())
		}
		if renew, ok := at("renewalTime"); ok {
			p["seconds_to_renewal"] = int64(renew.Sub(c.now).Seconds())
		}
	}
	return collect.NewObservation("certificate.state", model.SourceRef{System: "k8s", Query: "GET /apis/cert-manager.io/v1/namespaces/" + u.GetNamespace() + "/certificates/" + u.GetName()},
		ts, model.ResourceRef{Kind: "certificate", Namespace: u.GetNamespace(), Name: u.GetName()}, p, 1.0)
}

// allCertificates reports every Certificate, and who uses the ones that need a look.
func (c *run) allCertificates(ctx context.Context, ns string) []model.Observation {
	list, _ := c.custom(ctx, certificateGVR, ns)
	var out []model.Observation
	for i := range list {
		p := map[string]any{}
		o := c.certificateState(&list[i], p)
		if needsLook(p) {
			p["used_by"] = c.usersOf(ctx, ns, &list[i])
			c.issuance(ctx, &list[i], p)
			o = c.certificateState(&list[i], p)
		}
		out = append(out, o)
	}
	return out
}

// needsLook reports a certificate that is not issued, not valid or late.
func needsLook(p map[string]any) bool {
	left, issued := p["seconds_left"].(int64)
	renew, planned := p["seconds_to_renewal"].(int64)
	return !issued && p["ready"] == false || issued && (left <= 0 || !planned || renew < 0)
}

// usersOf names the Ingresses and Gateways that use the Secret of a Certificate.
// They are listed once per scan, and only when a certificate needs a look.
func (c *run) usersOf(ctx context.Context, scope string, u *unstructured.Unstructured) []any {
	secret, out := nested(u.Object, "spec", "secretName"), []any{}
	if secret == "" {
		return out
	}
	ingresses, _ := c.ingressesIn(ctx, scope)
	for i := range ingresses {
		if g := &ingresses[i]; g.Namespace == u.GetNamespace() && ingressSecrets(g)[secret] {
			out = append(out, "ingress/"+g.Namespace+"/"+g.Name)
		}
	}
	gateways, _ := c.custom(ctx, gatewayGVR, scope)
	for i := range gateways {
		if g := &gateways[i]; g.GetNamespace() == u.GetNamespace() && gatewaySecrets(g)[secret] {
			out = append(out, "gateway/"+g.GetNamespace()+"/"+g.GetName())
		}
	}
	return out
}

func (c *run) collectCertificate(ctx context.Context, scope *collect.ScopePlan, ns, name string) ([]model.Observation, []model.SourceRef, error) {
	if c.dyn == nil {
		return nil, nil, errors.New("this connection cannot read cert-manager")
	}
	u, err := c.dyn.Resource(certificateGVR).Namespace(ns).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		c.unread(err, certificateGVR.Resource, ns)
		return nil, nil, fmt.Errorf("get certificate %s/%s: %w", ns, name, err)
	}
	p := map[string]any{"target": true, "used_by": c.usersOf(ctx, ns, u)}
	c.issuance(ctx, u, p)
	obs := []model.Observation{c.certificateState(u, p)}
	refs := []model.SourceRef{obs[0].Source}
	if evs, err := c.eventsFor(ctx, ns, "Certificate", name, scope.Window); err == nil {
		obs = append(obs, evs...)
	}
	return obs, refs, nil
}
