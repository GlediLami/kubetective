package prometheus

import (
	"context"
	"fmt"

	"github.com/GlediLami/kubetective/internal/collect"
	"github.com/GlediLami/kubetective/internal/model"
)

// maxClaims caps the volumes that are looked up.
const maxClaims = 10

// volumes reads how full the claims were that an earlier collector linked to a
// log about a full disk. The kubelet reports these metrics. A storage driver
// without them gives no answer, and that is no gap.
func (c *Collector) volumes(ctx context.Context, scope *collect.ScopePlan) (out []model.Observation, refs []model.SourceRef, err error) {
	n := 0
	for _, o := range scope.Prior {
		if o.Kind != "claim.storage" || n == maxClaims {
			continue
		}
		n++
		p := map[string]any{}
		var ref model.SourceRef
		var at summary
		for _, m := range [][3]string{
			{"used_percent", "kubelet_volume_stats_used_bytes", "kubelet_volume_stats_capacity_bytes"},
			{"inodes_percent", "kubelet_volume_stats_inodes_used", "kubelet_volume_stats_inodes"},
		} {
			sel := fmt.Sprintf(`{namespace=%q, persistentvolumeclaim=%q}`, o.Resource.Namespace, o.Resource.Name)
			query := fmt.Sprintf(`100 * max(%s%s) / max(%s%s)`, m[1], sel, m[2], sel)
			r := model.SourceRef{System: "prometheus", Query: query}
			refs = append(refs, r)
			qr, err := c.queryRange(ctx, scope, query)
			if err != nil {
				return out, refs, err
			}
			for _, s := range qr.Data.Result {
				if sum := seriesSummary(s.Values); sum.count > 0 {
					p[m[0]] = sum.max
					if m[0] == "used_percent" {
						ref, at = r, sum
					}
				}
			}
		}
		if _, ok := p["used_percent"]; ok {
			out = append(out, collect.NewObservation("volume.usage", ref, at.lastTs, o.Resource, p, 1.0))
		}
	}
	return out, refs, nil
}
