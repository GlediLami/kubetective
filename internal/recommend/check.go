package recommend

import (
	"regexp"

	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/score"
	"github.com/GlediLami/kubetective/internal/who"
	"github.com/GlediLami/kubetective/pkg/api"
)

// safeRE is what a Kubernetes name may hold. A record can come from anywhere,
// and people paste this command into a shell.
var safeRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9.:-]*[a-z0-9])?$`)

// Check returns a read-only command that shows whether the fix worked, or "".
func Check(res *api.InvestigationResult) string {
	top := score.Top(res.Hypotheses)
	if top == nil && len(res.Incident.Unexplained) == 0 {
		return ""
	}
	at := res.Incident.Target
	if top != nil {
		if found := who.Subject(res, top); at.Kind != "deployment" && at.Kind != "statefulset" && at.Kind != "daemonset" || about(top.Category) {
			at = found
		}
		if up, ok := who.Upstream(res, top); ok {
			at = up
		}
	}
	// The fix replaces the pod, so its name says nothing afterwards.
	at = workloadOf(res, at)
	if !safeRE.MatchString(at.Name) || at.Namespace != "" && !safeRE.MatchString(at.Namespace) {
		return ""
	}
	cmd := command(res, at, top)
	if cmd != "" && at.Namespace != "" {
		cmd += " -n " + at.Namespace
	}
	return cmd
}

// about reports a cause that sits on another object than the workload, so the
// rollout of the workload does not show whether it is gone.
func about(cat model.HypothesisCategory) bool {
	switch cat {
	case model.CatNodeDown, model.CatDrain, model.CatLoadBalancer, model.CatRouting, model.CatCertificate,
		model.CatAutoscaling, model.CatHPA, model.CatService, model.CatTerminating:
		return true
	}
	return false
}

// onDelete reports the update strategy that kubectl rollout status does not know.
func onDelete(res *api.InvestigationResult, at model.ResourceRef) bool {
	for _, o := range res.Observations {
		if o.Kind == "workload.state" && o.Resource == at && (o.Payload["on_delete"] == true || o.Payload["strategy"] == "OnDelete") {
			return true
		}
	}
	return false
}

var plural = map[string]string{
	"persistentvolumeclaim": "pvc", "pvc": "pvc", "poddisruptionbudget": "pdb", "pdb": "pdb", "node": "node", "ingress": "ingress",
	"hpa": "hpa", "horizontalpodautoscaler": "hpa",
	"job": "job", "cronjob": "cronjob", "namespace": "namespace", "replicaset": "replicaset", "pod": "pod",
	// With the group, because other tools have kinds with these names too.
	"httproute": "httproutes.gateway.networking.k8s.io", "gateway": "gateways.gateway.networking.k8s.io", "certificate": "certificates.cert-manager.io",
	"kustomization": "kustomizations.kustomize.toolkit.fluxcd.io", "helmrelease": "helmreleases.helm.toolkit.fluxcd.io", "application": "applications.argoproj.io",
	"gitrepository": "gitrepositories.source.toolkit.fluxcd.io", "ocirepository": "ocirepositories.source.toolkit.fluxcd.io",
	"helmrepository": "helmrepositories.source.toolkit.fluxcd.io", "helmchart": "helmcharts.source.toolkit.fluxcd.io", "bucket": "buckets.source.toolkit.fluxcd.io",
}

func command(res *api.InvestigationResult, at model.ResourceRef, top *model.Hypothesis) string {
	if top != nil && top.Category == model.CatDrain && at.Kind != "pdb" {
		return "kubectl get pdb"
	}
	switch at.Kind {
	case "deployment", "statefulset", "daemonset":
		// rollout status waits forever, or refuses, while a strategy holds the
		// new version back.
		if onDelete(res, at) || top != nil && (top.Category == model.CatRollout || top.Category == model.CatScaledDown || top.Category == model.CatTerminating) {
			return "kubectl get " + at.Kind + " " + at.Name
		}
		return "kubectl rollout status " + at.Kind + "/" + at.Name
	case "service":
		if top != nil && top.Category == model.CatLoadBalancer {
			return "kubectl get service " + at.Name
		}
		return "kubectl get endpointslices -l kubernetes.io/service-name=" + at.Name
	}
	if k := plural[at.Kind]; k != "" {
		return "kubectl get " + k + " " + at.Name
	}
	return ""
}
