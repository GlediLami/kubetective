// Package diskfull says which disk is full when a program or the kubelet reports
// that no space is left, and when it is no disk at all. The exit code and the
// crash loop are the symptom then.
package diskfull

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/score"
)

// Percent of a volume that counts as full, and as not full. Between the two the
// metric proves nothing.
const (
	fullAt  = 98
	roomyAt = 90
)

type Analyzer struct{}

func New() *Analyzer { return &Analyzer{} }

func (a *Analyzer) ID() string   { return "diskfull" }
func (a *Analyzer) Name() string { return "Disk Full" }

// StatusLabel: the state of the pod is still the crash loop.
func (a *Analyzer) StatusLabel() string { return "" }
func (a *Analyzer) Precedence() int     { return 0 }

func (a *Analyzer) NeedsEvidence(_ model.Hypothesis) []analyze.EvidenceRequest { return nil }

func (a *Analyzer) Explain(f model.Finding) string { return f.Title + ": " + f.Description }

func (a *Analyzer) Supports(o model.Observation) bool {
	return analyze.SaysDiskFull(o) || analyze.KubeletDiskFull(o)
}

// facts are what the record holds besides the line.
type facts struct {
	mounts map[string]model.Observation // by pod/container
	claims map[string]model.Observation // claim.storage by pvc
	usage  map[string]model.Observation // volume.usage by pvc
	exits  map[string]int64
}

func (a *Analyzer) Analyze(_ context.Context, in *analyze.AnalysisInput) ([]model.Finding, []model.Hypothesis, []model.Evidence, error) {
	f := facts{mounts: map[string]model.Observation{}, claims: map[string]model.Observation{}, usage: map[string]model.Observation{}, exits: map[string]int64{}}
	node := map[string]string{}
	for _, o := range in.Observations {
		key := o.Resource.String()
		switch o.Kind {
		case "container.mounts":
			f.mounts[key+"/"+text(o, "container")] = o
		case "claim.storage":
			f.claims[key] = o
		case "volume.usage":
			f.usage[key] = o
		case "pod.state":
			node[key] = text(o, "node")
		case "container.terminated":
			if n, _ := analyze.PayloadInt64(o.Payload, "exit_code"); n != 0 {
				f.exits[key] = n
			}
		}
	}
	broken, oom, kills := analyze.Failing(in.Observations), analyze.OOMKilled(in.Observations), analyze.ProbeKills(in.Observations)
	var findings []model.Finding
	var hypotheses []model.Hypothesis
	var evidence []model.Evidence
	done := map[string]bool{}
	for _, o := range in.Observations {
		key := o.Resource.String()
		// The same line in the log of a pod that works is not an incident.
		if !a.Supports(o) || done[key] || !broken[key] {
			continue
		}
		c := analyze.NewCase("diskfull", o.Resource.Name)
		var claim string
		if o.Kind == "event.recorded" {
			c.For("event", "kubelet: "+analyze.Short(strings.TrimSpace(text(o, "message")), 200), score.WeightDecisive)
			c.For("node", "the kubelet writes to the disk of its node", score.WeightPrimary)
			claim = "The disk of " + nodeName(node[key]) + " is full, so the kubelet cannot start the pod"
		} else {
			lines := analyze.PayloadStrings(o.Payload, "lines")
			sign, at := analyze.LastDiskLine(lines)
			later, mount := otherReason(lines[at+1:], sign.Paths), f.mountOf(o, sign)
			room, all := f.room(o, sign, mount)
			// Then the line stays a fact, but it does not explain the exit.
			doubt := later != "" || all
			weight := score.WeightDecisive
			if doubt {
				weight = score.WeightContextual
			}
			c.For("line", fmt.Sprintf("log: %q", analyze.CleanLine(strings.TrimSpace(lines[at]))), weight)
			c.HasLog()
			if n := f.exits[key]; n != 0 && !doubt && kills[key] == 0 && !oom[key] {
				c.For("exit", fmt.Sprintf("the container ends with exit code %d", n), score.WeightPrimary)
			} else {
				c.For("broken", "the pod is not ready", score.WeightCorroborating)
			}
			claim = f.explain(c, o, sign, mount)
			if later != "" {
				c.Against("later", fmt.Sprintf("a later error in the log names another reason: %q", analyze.CleanLine(later)), score.WeightDecisive)
				c.HasLog()
			}
			if room != "" && doubt {
				c.Against("roomy", room, score.WeightDecisive)
			} else if room != "" {
				c.Against("roomy", room, score.WeightSupporting)
			}
		}
		if oom[key] {
			c.Against("oom", "OOMKilled present (more specific explanation)", score.WeightDecisive)
		}
		done[key] = true
		hypotheses = append(hypotheses, c.Hypothesis(claim, model.CatStorage))
		evidence = append(evidence, c.Evidence()...)
		findings = append(findings, model.Finding{ID: "diskfull." + o.Resource.Name, Analyzer: a.ID(), Severity: model.SevHigh, Title: "No space left", Description: claim, Timestamp: o.Timestamp})
	}
	return findings, hypotheses, evidence, nil
}

func text(o model.Observation, key string) string { s, _ := o.Payload[key].(string); return s }

func nodeName(n string) string {
	if n == "" {
		return "the node"
	}
	return "node " + n
}

var servers = map[string]struct {
	name  string
	image *regexp.Regexp
}{
	analyze.DiskPostgres: {"PostgreSQL", regexp.MustCompile(`(?i)postgre|timescale|pgvector|postgis|spilo|\bpg[-_]?\d`)},
	analyze.DiskMySQL:    {"MySQL", regexp.MustCompile(`(?i)mysql|mariadb|percona`)},
	analyze.DiskEtcd:     {"etcd", regexp.MustCompile(`(?i)\betcd\b`)},
}

// explain names the disk, or the limit, that the line is about.
func (f facts) explain(c *analyze.Case, o model.Observation, sign analyze.DiskSign, mount map[string]any) string {
	m := f.mountsOf(o)
	db, database := servers[sign.Kind]
	server := fromServer(sign, m)
	switch sign.Kind {
	case analyze.DiskEtcd:
		c.For("dbquota", "etcd stops writes at its size limit (--quota-backend-bytes), whatever the disk has left", score.WeightStrong)
		if !server {
			return "The etcd that the application writes to has reached the size limit of its database. This is a quota and not a full disk"
		}
		return "The database of etcd has reached its size limit. This is a quota and not a full disk"
	case analyze.DiskWatches:
		c.For("watches", "the call that failed asks for a file watch, and the kernel answers with the same error then", score.WeightStrong)
		return "The node gives the program no more file watches (inotify). No disk is full, although the error says so"
	}
	if database && !server && len(sign.Paths) == 0 {
		c.For("elsewhere", fmt.Sprintf("the message comes from a %s server, and the image of this container is none", db.name), score.WeightStrong)
		return fmt.Sprintf("The %s server that the application uses has no space left. The disk of this pod is not the problem", db.name)
	}
	path := str(mount, "mount_path")
	switch {
	case sign.Kind == analyze.DiskShm && mount == nil && m.Kind != "":
		c.For("shm", "the path is /dev/shm, and the pod mounts nothing there", score.WeightStrong)
		return "The shared memory of the container (/dev/shm) is full. It has 64 MiB unless the pod mounts a volume there. This is no disk"
	case mount != nil:
		return f.volume(c, o, mount, path, sign.Kind == analyze.DiskQuota)
	case m.Payload["outside_volumes"] == true:
		c.For("rootfs", "the path in the log is on no volume of the pod, so it is on the disk of its node", score.WeightStrong)
		if sign.Kind == analyze.DiskQuota {
			return "The application may write no more to the file system of its container, because a quota is used up"
		}
		return "The disk of " + nodeName(text(m, "node")) + " is full. The application writes to the file system of its container, which is on that disk"
	}
	if sign.Kind == analyze.DiskQuota {
		return "The application may write no more, because a quota of its storage is used up. The log does not say on which volume"
	}
	return "The application has no space left to write. The log does not say on which volume"
}

func (f facts) mountsOf(o model.Observation) model.Observation {
	return f.mounts[o.Resource.String()+"/"+text(o, "container")]
}

// fromServer reports a message of a database server in the log of that server.
func fromServer(sign analyze.DiskSign, m model.Observation) bool {
	db, ok := servers[sign.Kind]
	return ok && db.image.MatchString(text(m, "image"))
}

// mountOf returns the mount that the line is about, or nil.
func (f facts) mountOf(o model.Observation, sign analyze.DiskSign) (mount map[string]any) {
	m := f.mountsOf(o)
	mounts := analyze.PayloadMaps(m.Payload, "mounts")
	if len(sign.Paths) == 0 && fromServer(sign, m) {
		return onlyClaim(mounts)
	}
	for _, v := range mounts {
		if v["written"] == true {
			mount = v
		}
	}
	return mount
}

// room says that the measured volume was not full. all is set when its inodes were
// measured too, because without them it can hold too many files.
func (f facts) room(o model.Observation, sign analyze.DiskSign, mount map[string]any) (fact string, all bool) {
	switch sign.Kind {
	case analyze.DiskFull, analyze.DiskPostgres, analyze.DiskMySQL:
	default:
		return "", false // a limit that has nothing to do with the room on the volume
	}
	if str(mount, "backing") != "claim" {
		return "", false
	}
	u, ok := f.usage[model.ResourceRef{Kind: "pvc", Namespace: o.Resource.Namespace, Name: str(mount, "claim")}.String()]
	used, _ := analyze.PayloadFloat(u.Payload, "used_percent")
	inodes, known := analyze.PayloadFloat(u.Payload, "inodes_percent")
	switch {
	case !ok || used >= roomyAt || inodes >= roomyAt:
		return "", false
	case !known:
		return fmt.Sprintf("Prometheus: at most %.0f%% of the volume was used. How many inodes is not known", used), false
	}
	return fmt.Sprintf("Prometheus: at most %.0f%% of the volume and %.0f%% of its inodes were used", used, inodes), true
}

func str(m map[string]any, key string) string { s, _ := m[key].(string); return s }

func onlyClaim(mounts []map[string]any) (out map[string]any) {
	for _, m := range mounts {
		if str(m, "backing") != "claim" {
			continue
		} else if out != nil && str(out, "claim") != str(m, "claim") {
			return nil
		}
		out = m
	}
	return out
}

// volume explains a path that is on a volume of the pod.
func (f facts) volume(c *analyze.Case, o model.Observation, m map[string]any, path string, quota bool) string {
	name := str(m, "volume")
	switch str(m, "backing") {
	case "claim":
		return f.claim(c, o, str(m, "claim"), path, quota)
	case "emptydir":
		size := str(m, "size_limit")
		if m["memory"] == true {
			limit := "no sizeLimit"
			if size != "" {
				limit = "sizeLimit " + size
			}
			c.For("memorydir", fmt.Sprintf("%s is the emptyDir volume %s, which is in memory and has %s", path, name, limit), score.WeightStrong)
			if size == "" {
				return fmt.Sprintf("The emptyDir volume %s in memory is full. It has no sizeLimit, so the memory of the pod or of the node bounds it", name)
			}
			return fmt.Sprintf("The emptyDir volume %s in memory is full. Its sizeLimit is %s", name, size)
		}
		c.For("nodedir", fmt.Sprintf("%s is the emptyDir volume %s, which is on the disk of the node", path, name), score.WeightStrong)
		if quota {
			return fmt.Sprintf("The emptyDir volume %s may hold no more, because a quota is used up", name)
		}
		// Above its sizeLimit the kubelet evicts a pod. The write itself does not fail.
		return fmt.Sprintf("The disk of %s is full. The application writes to the emptyDir volume %s, which is on that disk", nodeName(text(f.mounts[o.Resource.String()+"/"+text(o, "container")], "node")), name)
	case "hostpath":
		c.For("nodedir", fmt.Sprintf("%s is the hostPath volume %s, which is a directory of the node", path, name), score.WeightStrong)
		return fmt.Sprintf("The disk of the node behind the hostPath volume %s is full", name)
	}
	c.For("othervolume", fmt.Sprintf("%s is the volume %s", path, name), score.WeightCorroborating)
	return fmt.Sprintf("The volume %s is full", name)
}

func (f facts) claim(c *analyze.Case, o model.Observation, name, path string, quota bool) string {
	ref := model.ResourceRef{Kind: "pvc", Namespace: o.Resource.Namespace, Name: name}
	info := f.claims[ref.String()]
	size := ""
	if s := text(info, "capacity"); s != "" && s != "0" {
		size = " (" + s + ")"
	}
	c.For("claim", fmt.Sprintf("%s is the PersistentVolumeClaim %s%s", path, name, size), score.WeightStrong)
	claim := fmt.Sprintf("The volume of PersistentVolumeClaim %s%s is full", name, size)
	if quota {
		claim = fmt.Sprintf("The storage behind PersistentVolumeClaim %s%s takes no more, because a quota is used up", name, size)
	}
	if grows, ok := info.Payload["expandable"].(bool); ok && grows {
		c.For("growable", fmt.Sprintf("its StorageClass %s allows a claim to grow", text(info, "storage_class")), score.WeightContextual)
	} else if ok {
		c.For("fixedsize", fmt.Sprintf("its StorageClass %s does not allow a claim to grow", text(info, "storage_class")), score.WeightContextual)
	}
	u, ok := f.usage[ref.String()]
	if !ok {
		return claim
	}
	used, _ := analyze.PayloadFloat(u.Payload, "used_percent")
	inodes, _ := analyze.PayloadFloat(u.Payload, "inodes_percent")
	switch {
	case used >= fullAt:
		c.For("usage", fmt.Sprintf("Prometheus: %.0f%% of the volume was used", used), score.WeightPrimary)
	case inodes >= fullAt:
		c.For("usage", fmt.Sprintf("Prometheus: %.0f%% of its inodes were used, and %.0f%% of its space", inodes, used), score.WeightPrimary)
		claim = fmt.Sprintf("The volume of PersistentVolumeClaim %s%s has no inodes left. It holds too many files", name, size)
	}
	return claim
}
