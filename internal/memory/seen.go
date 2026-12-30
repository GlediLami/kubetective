package memory

import (
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/record"
	"github.com/GlediLami/kubetective/internal/score"
)

const (
	// sameIncident is the time within which a second investigation is taken to
	// look at the same incident, not at a new one.
	sameIncident = time.Hour
	// rolloutTime is how long an applied action gets before its effect is judged.
	rolloutTime = 2 * time.Minute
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
	later := []look{{at: now, workload: workload, cause: top.Category}}
	var out []model.PastIncident
	for _, id := range ids {
		if id == normalizeID(cur.ID) {
			continue
		}
		past, err := store.Load(id)
		if err != nil || past.Meta.ClusterID != cur.Meta.ClusterID {
			continue
		}
		at, pt := record.Created(id), topOf(past)
		seen := look{at: at, workload: workloadOf(past), healthy: healthy(past)}
		if pt != nil {
			seen.cause = pt.Category
		}
		if at.Before(now) {
			later = append(later, seen)
		}
		if past.Resolution == nil && past.Tried == nil && now.Sub(at) < sameIncident {
			continue
		}
		// Right after an action its rollout still runs. Nothing came back yet.
		if past.Resolution == nil && past.Tried != nil && now.Sub(past.Tried.At) < rolloutTime {
			continue
		}
		if pt == nil {
			continue
		}
		same := pt.Category == top.Category && seen.workload == workload
		if !same && pt.Claim != top.Claim {
			continue
		}
		p := model.PastIncident{ID: id, At: at, Target: past.Meta.Target, Cause: pt.Claim, SameWorkload: same, Resolution: past.Resolution}
		switch {
		case p.Resolution != nil || past.Tried == nil:
		case helped(later, seen, past.Tried.At):
			p.Resolution = past.Tried
		default:
			p.Tried = past.Tried
		}
		out = append(out, p)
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

// look is what one investigation found on a workload.
type look struct {
	at       time.Time
	workload string
	cause    model.HypothesisCategory
	healthy  bool
}

// helped reports whether the workload was seen healthy after the action, and
// the same cause did not return at once, as it does when GitOps undoes it.
func helped(later []look, past look, applied time.Time) bool {
	ok := false
	for _, l := range later {
		if l.workload != past.workload || !l.at.After(applied) {
			continue
		}
		if l.cause == past.cause && l.at.Sub(applied) < sameIncident {
			return false
		}
		ok = ok || l.healthy
	}
	return ok
}

// healthy reports whether an investigation saw pods, and nothing wrong. One that
// could read nothing found nothing wrong either.
func healthy(inc *model.Incident) bool {
	if inc.Result == nil || len(inc.Result.Hypotheses) > 0 || len(analyze.Symptoms(inc.Observations)) > 0 {
		return false
	}
	return slices.ContainsFunc(inc.Observations, func(o model.Observation) bool { return o.Kind == "pod.state" })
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
