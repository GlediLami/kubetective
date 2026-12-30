package analyze

import (
	"fmt"
	"strings"

	"github.com/GlediLami/kubetective/internal/model"
)

// Provisioner is the program that has to make the volume of a claim.
type Provisioner struct {
	Name                string // as the StorageClass calls it
	Workload, Namespace string // deployment/local-path-provisioner, empty when it was not found
	Problem             string // why it does not run, or empty
	Age                 int64  // of the claim, in seconds
}

// ProvisionerOf reads it out of a pvc.state.
func ProvisionerOf(o model.Observation) (Provisioner, bool) {
	p := Provisioner{Name: str(o.Payload, "provisioner"), Problem: str(o.Payload, "provisioner_problem")}
	p.Age, _ = PayloadInt64(o.Payload, "age_seconds")
	if ref := strings.Split(str(o.Payload, "provisioner_workload"), "/"); len(ref) == 3 {
		p.Workload, p.Namespace = ref[0]+"/"+ref[2], ref[1]
	}
	return p, o.Kind == "pvc.state" && p.Name != ""
}

// Text says who should make the volume, and what is known about it.
func (p Provisioner) Text() string {
	s := fmt.Sprintf("The provisioner %s has to make it", p.Name)
	switch {
	case p.Problem == "scaled to 0":
		return s + fmt.Sprintf(", and %s in %s is scaled to 0", p.Workload, p.Namespace)
	case p.Problem != "":
		return s + fmt.Sprintf(", and %s in %s does not run (%s)", p.Workload, p.Namespace, p.Problem)
	case p.Workload != "":
		return s + fmt.Sprintf(" and did not yet, although %s in %s runs", p.Workload, p.Namespace)
	}
	return s + " and does not react"
}
