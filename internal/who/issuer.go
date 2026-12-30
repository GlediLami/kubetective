package who

import (
	"strings"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/model"
)

// OfIssuer takes the side from the issuer of a certificate, when that is the fault. The
// list of what is broken and the list of risks use the same answer.
func OfIssuer(o model.Observation) (side model.Side, reason string, ok bool) {
	issuer, _ := o.Payload["issuer"].(string)
	_, issued := analyze.PayloadInt64(o.Payload, "seconds_left")
	shared := strings.HasPrefix(issuer, "clusterissuer/")
	switch o.Payload["issuer_state"] {
	case "missing":
		switch {
		case !shared:
			return model.SideWorkload, "The Issuer has to be in the namespace of the certificate, and it is not there.", true
		case issued:
			return model.SideSetup, "The ClusterIssuer is shared by the whole cluster. It issued this certificate and is gone now.", true
		}
		return model.SideUnclear, "The certificate can name the wrong ClusterIssuer, or the ClusterIssuer is missing.", true
	case "not-ready":
		if shared {
			return model.SideSetup, "The ClusterIssuer is shared by the whole cluster, and it does not work.", true
		}
	}
	return "", "", false
}

func ofCertificate(v *view) answer {
	for _, o := range v.about("certificate.state") {
		if side, reason, ok := OfIssuer(o); ok {
			return answer{side: side, reason: reason}
		}
	}
	return answer{side: model.SideUnclear}
}
