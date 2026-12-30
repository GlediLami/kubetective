package kubernetes

import (
	"context"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"

	"github.com/GlediLami/kubetective/internal/collect"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/pkg/api"
)

// cronState says what holds a CronJob up: it is suspended, or its runs stand in each
// other's way. runs are its Jobs, the newest first. A CronJob in order has no such fact.
func (c *run) cronState(ctx context.Context, cj *batchv1.CronJob, runs []*batchv1.Job, ref model.SourceRef) []model.Observation {
	p := map[string]any{}
	switch {
	case cj.Spec.Suspend != nil && *cj.Spec.Suspend:
		p["suspended"] = true
	case cj.Spec.ConcurrencyPolicy == batchv1.ForbidConcurrent:
		c.skippedRuns(ctx, cj, runs, p)
	case cj.Spec.ConcurrencyPolicy == batchv1.ReplaceConcurrent:
		c.replacedRuns(ctx, cj, p)
	}
	if len(p) == 0 {
		return nil
	}
	return []model.Observation{collect.NewObservation("cronjob.state", ref, cj.CreationTimestamp.Time,
		model.ResourceRef{Kind: "cronjob", Namespace: cj.Namespace, Name: cj.Name}, p, 1.0)}
}

func (c *run) cronEvents(ctx context.Context, cj *batchv1.CronJob, reasons ...string) (out []corev1.Event) {
	_, _ = c.eventsFor(ctx, cj.Namespace, "CronJob", cj.Name, api.Window{}) // fills the cache
	for _, ev := range c.events[cj.Namespace].items {
		if ev.InvolvedObject.Kind != "CronJob" || ev.InvolvedObject.Name != cj.Name {
			continue
		}
		for _, r := range reasons {
			if ev.Reason == r {
				out = append(out, ev)
			}
		}
	}
	return out
}

// skippedRuns counts the runs that were left out since the oldest active Job began.
func (c *run) skippedRuns(ctx context.Context, cj *batchv1.CronJob, runs []*batchv1.Job, p map[string]any) {
	var active *batchv1.Job
	for _, j := range runs {
		if j.Status.Active > 0 && !finished(j) {
			active = j
		}
	}
	if active == nil {
		return
	}
	skipped := int64(0)
	for _, ev := range c.cronEvents(ctx, cj, "JobAlreadyActive") {
		first, last := ev.FirstTimestamp.Time, eventTime(&ev)
		switch {
		case last.Before(active.CreationTimestamp.Time):
		case first.Before(active.CreationTimestamp.Time):
			skipped++ // the rest of the count can belong to an earlier run
		default:
			skipped += int64(max(ev.Count, 1))
		}
	}
	if skipped == 0 {
		return
	}
	p["concurrency_policy"], p["active_job"], p["skipped"] = "Forbid", active.Name, skipped
	p["active_since"] = active.CreationTimestamp.UTC().Format(time.RFC3339)
	p["active_seconds"] = secondsSince(active.CreationTimestamp.Time, c.now)
	longest := int64(0)
	for _, j := range runs {
		if t := j.Status.CompletionTime; t != nil && j.Status.StartTime != nil {
			longest = max(longest, int64(t.Sub(j.Status.StartTime.Time).Seconds()))
		}
	}
	if longest > 0 {
		p["usual_seconds"] = longest
	}
}

// replacedRuns counts the runs that were stopped for the next one, when none finished.
func (c *run) replacedRuns(ctx context.Context, cj *batchv1.CronJob, p map[string]any) {
	if len(c.cronEvents(ctx, cj, "SawCompletedJob")) > 0 {
		return
	}
	stopped := int64(0)
	var first time.Time
	for _, ev := range c.cronEvents(ctx, cj, "SuccessfulDelete") {
		stopped += int64(max(ev.Count, 1))
		if t := eventTime(&ev); first.IsZero() || t.Before(first) {
			first = t
		}
	}
	if done := cj.Status.LastSuccessfulTime; stopped < 2 || done != nil && done.After(first) {
		return
	}
	p["concurrency_policy"], p["replaced"], p["replaced_seconds"] = "Replace", stopped, secondsSince(first, c.now)
	if len(cj.Status.Active) > 0 {
		p["active_job"] = cj.Status.Active[0].Name
	}
	if done := cj.Status.LastSuccessfulTime; done != nil {
		p["last_success"] = done.UTC().Format(time.RFC3339)
	}
}

func finished(j *batchv1.Job) bool {
	for _, cond := range j.Status.Conditions {
		if (cond.Type == batchv1.JobComplete || cond.Type == batchv1.JobFailed) && cond.Status == corev1.ConditionTrue {
			return true
		}
	}
	return false
}
