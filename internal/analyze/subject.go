package analyze

import (
	"strings"

	"github.com/GlediLami/kubetective/internal/model"
)

// AtZero says that the target runs no pods because it has 0 replicas, and who
// did that when a mark shows it. That is something to know and no fault.
func AtZero(target model.ResourceRef, obs []model.Observation) string {
	for _, o := range obs {
		if o.Kind != "deployment.state" && o.Kind != "workload.state" || o.Resource != target {
			continue
		}
		want, known := PayloadInt64(o.Payload, "desired_replicas")
		left, _ := PayloadInt64(o.Payload, "replicas")
		if !known || want != 0 || left != 0 || strings.EqualFold(target.Kind, "daemonset") {
			return ""
		}
		who := OnPurpose(o)
		if who == "" {
			who = "No mark shows who set that"
		}
		return target.String() + " has 0 replicas, so it runs no pods. " + who
	}
	return ""
}
