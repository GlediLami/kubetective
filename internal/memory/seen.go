package memory

import (
	"sort"
	"strings"
	"time"

	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/record"
	"github.com/GlediLami/kubetective/internal/score"
)

const (
	// sameIncident is the time within which a second investigation is taken to
	// look at the same incident, not at a new one.
	sameIncident = time.Hour
	// seenScan bounds how many records are read per investigation.
	seenScan = 500
	// seenMax is how many past incidents a report shows.
	seenMax = 3
)

// SeenBefore finds earlier incidents with the same cause: the same kind of
// cause on the same workload, or the very same claim on another one. Similar
// compares which observations exist, which is nearly equal for any two live
// incidents. This compares verdicts.
func SeenBefore(store *record.Store, cur *model.Incident, now time.Time) []model.PastIncident {
	top := topOf(cur)
	if store == nil || top == nil {
		return nil
	}
	ids, err := store.List()
	if err != nil {
		return nil
	}
	if len(ids) > seenScan {
		ids = ids[:seenScan]
	}
	workload := workloadOf(cur)
	var out []model.PastIncident
	for _, id := range ids {
		if id == normalizeID(cur.ID) {
			continue
		}
		past, err := store.Load(id)
		if err != nil || past.Meta.ClusterID != cur.Meta.ClusterID {
			continue
		}
		at := record.Created(id)
		if past.Resolution == nil && now.Sub(at) < sameIncident {
			continue
		}
		pt := topOf(past)
		if pt == nil {
			continue
		}
		same := pt.Category == top.Category && workloadOf(past) == workload
		if !same && pt.Claim != top.Claim {
			continue
		}
		out = append(out, model.PastIncident{
			ID: id, At: at, Target: past.Meta.Target, Cause: pt.Claim,
			SameWorkload: same, Resolution: past.Resolution,
		})
	}
	// The same workload first, then incidents with a known fix. List is newest
	// first, and a stable sort keeps that.
	rank := func(p model.PastIncident) int {
		n := 0
		if !p.SameWorkload {
			n += 2
		}
		if p.Resolution == nil {
			n++
		}
		return n
	}
	sort.SliceStable(out, func(i, j int) bool { return rank(out[i]) < rank(out[j]) })
	if len(out) > seenMax {
		out = out[:seenMax]
	}
	return out
}

func topOf(inc *model.Incident) *model.Hypothesis {
	if inc == nil || inc.Result == nil {
		return nil
	}
	return score.Top(inc.Result.Hypotheses)
}

// workloadOf names the workload an incident is about. A pod name changes with
// every rollout, so pods are followed to their owner.
func workloadOf(inc *model.Incident) string {
	parts := strings.Split(inc.Meta.Target, "/")
	if len(parts) != 3 {
		return inc.Meta.Target
	}
	kind, ns, name := parts[0], parts[1], parts[2]
	if kind != "pod" {
		return ns + "/" + name
	}
	owner := map[string]string{}
	for _, o := range inc.Observations {
		if o.Kind == "resource.owner" && o.Resource.Namespace == ns {
			if n, _ := o.Payload["owner_name"].(string); n != "" {
				owner[o.Resource.Name] = n
			}
		}
	}
	for i := 0; i < 3 && owner[name] != ""; i++ {
		name = owner[name]
	}
	return ns + "/" + name
}
