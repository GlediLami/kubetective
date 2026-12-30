package kubernetes

import (
	"context"
	"slices"
	"strings"
	"time"
	"unicode"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/GlediLami/kubetective/internal/collect"
	"github.com/GlediLami/kubetective/internal/model"
)

// DefaultOwnerKeys are the labels and annotations that name an owner. A key
// without a slash also matches behind any prefix, such as example.com/team.
var DefaultOwnerKeys = []string{"owner", "team", "contact"}

const (
	maxOwnerNotes = 3
	maxOwnerText  = 80
)

// WithOwnerKeys sets which labels and annotations name an owner. Without keys
// the defaults stay. The one key "none" switches it off.
func (c *Collector) WithOwnerKeys(keys []string) *Collector {
	if len(keys) > 0 {
		c.ownerKeys, c.ownerChosen = keys, true
	}
	return c
}

func (c *run) noteOwner(kind, ns, name string, m metav1.ObjectMeta) {
	res := model.ResourceRef{Kind: strings.ToLower(kind), Namespace: ns, Name: name}
	if c.owners[res] {
		return
	}
	c.owners[res] = true
	var notes []any
	for _, want := range c.ownerKeys {
		for _, set := range []map[string]string{m.Labels, m.Annotations} {
			for _, key := range matching(set, want) {
				if v := ownerText(set[key]); v != "" && len(notes) < maxOwnerNotes {
					notes = append(notes, map[string]any{"key": ownerText(key), "contact": v})
				}
			}
		}
	}
	if len(notes) == 0 {
		return
	}
	payload := map[string]any{"contacts": notes}
	if c.ownerChosen {
		payload["chosen"] = true
	}
	// No time, so it stays out of the timeline.
	c.ownerNotes = append(c.ownerNotes, collect.NewObservation("resource.contact", model.SourceRef{System: "k8s", Query: "labels and annotations"},
		time.Time{}, res, payload, 1.0))
}

func matching(set map[string]string, want string) []string {
	var out []string
	for key := range set {
		name := key[strings.LastIndex(key, "/")+1:]
		if strings.EqualFold(key, want) || !strings.Contains(want, "/") && strings.EqualFold(name, want) {
			out = append(out, key)
		}
	}
	slices.Sort(out)
	return out
}

// ownerText keeps one short line. Anybody who may edit the object wrote it.
func ownerText(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		if !unicode.IsPrint(r) {
			return -1
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > maxOwnerText {
		s = strings.TrimSpace(string(r[:maxOwnerText-1])) + "…"
	}
	return s
}

// namespaceOwner reads the labels of the namespace. They are the last resort, so
// they are not read when something in it already names an owner.
func (c *run) namespaceOwner(ctx context.Context, ns string) {
	if ns == "" || len(c.ownerNotes) > 0 || slices.Equal(c.ownerKeys, []string{"none"}) {
		return
	}
	obj, err := c.client.CoreV1().Namespaces().Get(ctx, ns, metav1.GetOptions{})
	if err != nil {
		c.unreadFor(err, "namespaces", ns, "whether the namespace names an owner", needTrouble)
		return
	}
	c.noteOwner("namespace", "", ns, obj.ObjectMeta)
}
