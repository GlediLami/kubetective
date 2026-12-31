package scan

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/collect/gitops"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/together"
)

// Types of an Item.
const (
	TypeWorkload = "workload"
	TypeUpdate   = "update"
	TypeCustom   = "custom-resource"
)

// beyond is what a scan finds besides broken workloads.
type beyond struct {
	updates []Item
	custom  []customFault
	early   []Item // what nobody can judge yet
}

// lookBeyond reads Flux, Argo CD and the custom resources. A failure that a
// broken workload explains is added to that workload and gets no line.
func lookBeyond(ctx context.Context, client kubernetes.Interface, opt Options, items []Item, meta map[string]objectMeta, res *Result) (*beyond, error) {
	out := &beyond{}
	if opt.Dynamic == nil {
		res.NotCovered = append([]string{"Flux", "Argo CD", "custom resources"}, NotCovered...)
		return out, nil
	}
	kinds, missed, err := served(client)
	if err != nil {
		res.uncheck("Flux, Argo CD and custom resources")
		return out, nil
	}
	res.uncheck(missed...)
	serves := func(gr schema.GroupResource) (schema.GroupVersionResource, bool) {
		k, ok := kinds[gr]
		return k.GroupVersionResource, ok
	}
	updates, err := gitops.List(ctx, opt.Dynamic, serves, opt.Namespace, opt.Now)
	if err != nil {
		return nil, err
	}
	res.uncheck(updates.Missed...)
	// The lists are shared, so this asks nothing again.
	if opt.seen.deploys, _, err = gitops.Deploys(ctx, opt.Dynamic, serves, opt.Namespace, opt.Now.Add(-deployAge), opt.Now); err != nil {
		return nil, err
	}
	custom, all, err := customResources(ctx, opt.Dynamic, kinds, listRights(ctx, client, opt.Namespace), opt)
	if err != nil {
		return nil, err
	}
	res.uncheck(custom.missed...)
	if custom.stats.Kinds > 0 || len(custom.stats.NotAllowed) > 0 || len(custom.stats.Limits) > 0 {
		res.CustomResources = &custom.stats
	}
	custom.causes(all)
	custom.explained(items, meta, all)
	out.custom = custom.faults
	out.updates = updateItems(ctx, updates, items, meta, out, opt, res)
	var young []customFault
	for _, f := range out.custom {
		if f.young {
			young = append(young, f)
		}
	}
	out.custom = slices.DeleteFunc(out.custom, func(f customFault) bool { return f.young })
	out.early = append(out.early, earlyCustom(young, opt.Now)...)
	return out, nil
}

// updateItems makes a line for each failed update that nothing else explains.
func updateItems(ctx context.Context, us *gitops.Updates, items []Item, meta map[string]objectMeta, seen *beyond, opt Options, res *Result) []Item {
	managers := map[string]map[model.ResourceRef]bool{}
	for i := range items {
		if ctx.Err() != nil {
			return nil // Run reports it
		}
		if it := &items[i]; it.Type == TypeWorkload {
			m := meta[it.Target.String()]
			managers[it.Target.String()] = us.Managers(gitops.Workload{ResourceRef: it.Target, Labels: m.labels, Annotations: m.annotations})
		}
	}
	managed := func(u gitops.Update, it *Item) bool { return managers[it.Target.String()][u.Ref] }
	var out []Item
	for _, f := range us.Failing {
		if hookItem(f, items, true) {
			continue
		}
		fact := f.Fact(opt.Now)
		class := analyze.FailedUpdate(fact).Class
		key := f.Ref.String() + updateClass(class)
		if behind := explains(class, analyze.UpdateObjects(fact), items, func(it *Item) bool { return managed(f.Update, it) }); len(behind) > 0 {
			for _, it := range behind {
				it.also(f.Ref.String(), key)
			}
			continue
		}
		if class == analyze.UpdateHealth && seen.holdsUp(analyze.UpdateObjects(fact), f.Ref.String(), key, false) {
			continue
		}
		it := Item{Type: TypeUpdate, Target: f.Ref, Symptom: symptomOf(f.Update), pod: f.Ref, key: key, names: analyze.UpdateObjects(fact)}
		if !f.Since.IsZero() {
			at := f.Since.UTC()
			it.Since = &at
		}
		for _, a := range f.Affects {
			it.Affects = append(it.Affects, a.String())
			// When the source is back, what it held back may fail for a moment more.
			it.seen = append(it.seen, a.String()+waiting)
		}
		out = append(out, it)
	}
	seen.early = earlyUpdates(us, items, managed, seen, opt)
	var alone []string
	for _, u := range us.Degraded {
		found := false
		for i := range items {
			if managed(u, &items[i]) {
				items[i].also(u.Ref.String(), "")
				found = true
			}
		}
		if !found {
			alone = append(alone, u.Ref.String())
		}
	}
	note := func(format string, refs []string) {
		if len(refs) > 0 {
			res.Notes = append(res.Notes, fmt.Sprintf(format, some(refs, maxExamples)))
		}
	}
	note("Argo CD calls these Degraded, and no broken workload of this scan belongs to them: %s", alone)
	note("suspended, so no update goes in: %s", names(us.Suspended))
	note("OutOfSync, and not set to sync that by itself: %s", names(us.Drifted))
	var held []string
	for _, u := range us.Held {
		held = append(held, fmt.Sprintf("%s (differs from Git since some time after its last sync, %s, %s ago)", u.Ref, u.LastSync.UTC().Format("2006-01-02 15:04 UTC"), analyze.Age(opt.Now.Sub(u.LastSync))))
	}
	note("automated sync is on, and a newer revision of Git did not go in. A sync window of the project is one possible reason: %s", held)
	note("Flux cannot fetch these, and no active Kustomization or HelmRelease uses them: %s", names(us.Unused))
	note("Flux cannot fetch these, and this scan could not read everything that may use them: %s", names(us.Unsure))
	return out
}

// earlyUpdates are the updates that can still go in. One that waits for a broken
// workload or a custom resource is listed there, without a mark in the state file.
func earlyUpdates(us *gitops.Updates, items []Item, managed func(gitops.Update, *Item) bool, seen *beyond, opt Options) []Item {
	var out []Item
	for _, f := range us.Early {
		if hookItem(f, items, false) {
			continue
		}
		fact := f.Fact(opt.Now)
		class := analyze.FailedUpdate(fact).Class
		if f.State == gitops.StateProgressing {
			class = analyze.UpdateHealth
		}
		if behind := explains(class, analyze.UpdateObjects(fact), items, func(it *Item) bool { return managed(f.Update, it) }); len(behind) > 0 {
			for _, it := range behind {
				if f.State != gitops.StateProgressing { // that one has not failed
					it.also(f.Ref.String(), "")
				}
			}
			continue
		}
		if f.State != gitops.StateProgressing && class == analyze.UpdateHealth && seen.holdsUp(analyze.UpdateObjects(fact), f.Ref.String(), "", true) {
			continue
		}
		out = append(out, earlyUpdate(f, opt.Now))
	}
	return out
}

// hookItem adds a failed update to the broken workload that is its hook. Both are
// one problem, and the hook has the reason.
func hookItem(f gitops.Failing, items []Item, old bool) bool {
	for _, h := range f.Hooks {
		for i := range items {
			it := &items[i]
			if it.Target != h.Ref {
				continue
			}
			it.HookOf = h.When + " hook of " + f.Ref.String()
			if old {
				it.seen = append(it.seen, f.Ref.String())
			}
			return true
		}
	}
	return false
}

func names(refs []model.ResourceRef) []string {
	var out []string
	for _, r := range refs {
		out = append(out, r.String())
	}
	return out
}

const waiting = "#waiting"

// updateClass is the part of a state key that tells real changes apart. A new
// message is no new problem. An update that waited and now fails itself is one,
// and so is one that goes in again and whose pods then fail.
func updateClass(class analyze.UpdateClass) string {
	switch class {
	case analyze.UpdateWaits, analyze.UpdateNoSource:
		return waiting
	case analyze.UpdateHealth, analyze.UpdateTimeout, analyze.UpdateTest:
		return "#health"
	}
	return ""
}

func symptomOf(u gitops.Update) string {
	if u.Reason == "" {
		return u.State
	}
	return u.State + ": " + u.Reason
}

// explains finds the broken workloads that an update waits for. Only a health
// check or a timeout can be their fault. A field that is not valid is not.
func explains(class analyze.UpdateClass, named []model.ResourceRef, items []Item, managed func(*Item) bool) []*Item {
	if class != analyze.UpdateHealth && class != analyze.UpdateTimeout {
		return nil
	}
	var out []*Item
	for i := range items {
		if slices.Contains(named, items[i].Target) || len(named) == 0 && managed(&items[i]) {
			out = append(out, &items[i])
		}
	}
	return out
}

func (it *Item) also(ref, key string) {
	it.AlsoFailing = append(it.AlsoFailing, ref)
	if key != "" {
		it.seen = append(it.seen, key)
	}
}

// holdsUp reports whether a custom resource that is not ready holds an update up.
// The resource keeps the line, because it has the reason.
// A resource that may still get ready explains only an update that may, too.
func (b *beyond) holdsUp(named []model.ResourceRef, update, key string, young bool) bool {
	for i := range b.custom {
		if f := &b.custom[i]; slices.Contains(named, f.id.ref()) && (young || !f.young) {
			f.also = append(f.also, update)
			if key != "" {
				f.alsoKeys = append(f.alsoKeys, key)
			}
			return true
		}
	}
	return false
}

// explained drops the custom resources whose own workload is broken: the
// Deployment that an operator made for them, or a pod that they own.
func (s *customSet) explained(items []Item, meta map[string]objectMeta, all map[objectID]customObject) {
	byRef := map[model.ResourceRef]objectID{}
	for id := range all {
		byRef[id.ref()] = id
	}
	behind := map[objectID]*Item{}
	for i := range items {
		it := &items[i]
		id, ok := byRef[it.Target]
		if m := meta[it.Target.String()]; !ok && m.owner.name != "" {
			id = m.owner
			_, ok = all[id]
		}
		for hop := 0; ok && hop < 5; hop++ {
			if behind[id] == nil {
				behind[id] = it
			}
			id, ok = ownerOf(id, all)
		}
	}
	s.faults = slices.DeleteFunc(s.faults, func(f customFault) bool {
		it := behind[f.id]
		if it != nil {
			it.also(f.id.ref().String(), f.stateKey())
		}
		return it != nil
	})
}

// missingRefRE is how an investigation names what a pod waits for.
var missingRefRE = regexp.MustCompile(`^Missing (?:key "[^"]+" in )?(\w+) "([^"]+)"`)

// foldMissing joins a workload that waits for a ConfigMap or Secret with the
// update that failed to bring exactly that one.
func foldMissing(items []Item) []Item {
	folded := map[int]bool{}
	for i, it := range items {
		m := missingRefRE.FindStringSubmatch(it.Cause)
		if m == nil || it.Category != model.CatMissingConfig && it.Category != model.CatMissingSecret {
			continue
		}
		missing := model.ResourceRef{Kind: strings.ToLower(m[1]), Namespace: it.Target.Namespace, Name: m[2]}
		for j := range items {
			u := &items[j]
			if u.Type != TypeUpdate || !slices.Contains(u.names, missing) {
				continue
			}
			u.Affects = append(u.Affects, it.Target.String())
			u.seen = append(append(u.seen, it.id()), it.seen...)
			u.Pods, u.PodsTotal = u.Pods+it.Pods, u.PodsTotal+it.PodsTotal
			folded[i] = true
			break
		}
	}
	out := []Item{}
	for i, it := range items {
		if !folded[i] {
			out = append(out, it)
		}
	}
	return out
}

// broughtBy names the failed update that should bring what a group waits for.
func broughtBy(groups []Group, items []Item) {
	for i := range groups {
		x := &groups[i]
		if x.Kind != together.ConfigMap && x.Kind != together.Secret {
			continue
		}
		ns, name, _ := strings.Cut(x.Name, "/")
		for j := range items {
			u := &items[j]
			if u.Type != TypeUpdate || !slices.Contains(u.names, model.ResourceRef{Kind: x.Kind, Namespace: ns, Name: name}) {
				continue
			}
			x.Root, x.Next = u.Target.String(), "repair "+u.Target.String()+" first: "+u.command()
			x.Facts = append(x.Facts, u.Target.String()+" should bring it, and that update failed")
			if u.Who != nil {
				x.Who = u.Who
			}
			break
		}
	}
}

// foldNamed drops the custom resources that a verdict already names. The pod that
// waits for one is the problem that people feel.
func foldNamed(items []Item, faults []customFault) []customFault {
	return slices.DeleteFunc(faults, func(f customFault) bool {
		for i := range items {
			it := &items[i]
			if it.Category == model.CatCustomResource && it.Target.Namespace == f.id.namespace && named(it.Cause, f.id.kind+" "+f.id.name) {
				it.also(f.id.ref().String(), customKey(f))
				return true
			}
		}
		return false
	})
}

// named reports a whole name in a text. A longer name does not count.
func named(text, name string) bool {
	_, rest, ok := strings.Cut(text, name)
	return ok && (rest == "" || strings.ContainsAny(rest[:1], ", :"))
}

// cut keeps the first max items and leaves some room for the updates. With many
// broken pods they would never be seen, and nothing else shows them.
func cut(work, updates []Item, most int) (kept, left []Item) {
	room := min(len(updates), max(1, most/4))
	if free := most - len(work); free > room {
		room = min(len(updates), free)
	}
	room = min(room, most)
	n := min(len(work), most-room)
	kept = append(append([]Item{}, work[:n]...), updates[:room]...)
	return kept, append(append([]Item{}, work[n:]...), updates[room:]...)
}
