package scan

import (
	"context"
	"fmt"
	"io"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"k8s.io/client-go/kubernetes"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/analyze/certificate"
	"github.com/GlediLami/kubetective/internal/analyze/webhook"
	k8scollect "github.com/GlediLami/kubetective/internal/collect/kubernetes"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/redact"
)

// Urgency orders the risks. A risk never counts as broken.
type Urgency string

const (
	Urgent Urgency = "high"
	Later  Urgency = "low"
	Note   Urgency = "note"
)

// maxRisks bounds the risks in text and markdown. The JSON has all of them.
const maxRisks = 10

// Risk is something that can break, or that can stop other things from starting.
type Risk struct {
	Kind    string            `json:"kind"` // webhook | certificate
	Urgency Urgency           `json:"urgency"`
	Target  model.ResourceRef `json:"target"`
	// Webhook is the name inside of the webhook configuration.
	Webhook string `json:"webhook,omitempty"`
	Text    string `json:"text"`
	Detail  string `json:"detail,omitempty"`
	// Blocks counts the broken workloads of this scan that it already stops.
	Blocks int        `json:"blocks,omitempty"`
	Who    *model.Who `json:"who,omitempty"`
	Next   string     `json:"next"`
	Check  string     `json:"check,omitempty"`
	// SameAs is the item of this scan that is broken behind the webhook.
	SameAs string `json:"same_as,omitempty"`

	behind []string // what the Service of a webhook belongs to
}

func (k Risk) key() string { return "risk/" + k.Kind + "/" + k.Target.String() + "/" + k.Webhook }

// stateKey has the urgency, so a risk that gets more urgent is new again.
func (k Risk) stateKey() string { return k.key() + "/" + string(k.Urgency) }

// findRisks reads the webhooks and certificates. It only names those that need a
// look.
// young are the certificates that cert-manager may still be at work on.
func findRisks(ctx context.Context, client kubernetes.Interface, opt Options) (risks []Risk, young []Item, missed []string) {
	obs, unchecked := k8scollect.Risks(ctx, client, opt.Dynamic, opt.Namespace, opt.Now, opt.CertPercent)
	out := []Risk{} // never null in JSON
	for _, o := range obs {
		if p, ok := webhook.Read(o); ok {
			r := webhookRisk(p)
			r.behind = analyze.PayloadStrings(o.Payload, "backed_by")
			out = append(out, r)
		} else if r, ok := certificateRisk(o); ok {
			out = append(out, r)
		} else if it, ok := earlyCertificate(o, opt.Now); ok {
			young = append(young, it)
		}
	}
	order := map[Urgency]int{Urgent: 0, Later: 1, Note: 2}
	sort.SliceStable(out, func(i, j int) bool {
		if a, b := order[out[i].Urgency], order[out[j].Urgency]; a != b {
			return a < b
		}
		return out[i].key() < out[j].key()
	})
	return out, young, unchecked
}

func webhookRisk(p webhook.Problem) Risk {
	r := Risk{Kind: "webhook", Target: p.Config, Webhook: p.Name, Detail: "It matches " + p.Blocks + "."}
	switch {
	case !p.Fails:
		r.Urgency = Note
		r.Text = fmt.Sprintf("Webhook %s cannot answer: %s. Its failurePolicy is Ignore, so nothing is refused. A request that it matches can wait up to %d s, and nothing checks it", p.Name, p.Why, p.Timeout)
	case p.Pods || p.Leases:
		r.Urgency = Urgent
		what := "New pods"
		if !p.Pods {
			what = "The signs of life of the nodes"
		}
		r.Text = fmt.Sprintf("Webhook %s cannot answer: %s. %s that it matches are refused, because its failurePolicy is Fail", p.Name, p.Why, what)
	default:
		r.Urgency = Later
		r.Text = fmt.Sprintf("Webhook %s cannot answer: %s. What it matches is refused, because its failurePolicy is Fail. It stops no pods", p.Name, p.Why)
	}
	if p.OwnPods && p.Fails {
		r.Detail += " It also matches the pods of its own Service, so they cannot come back by themselves."
	}
	r.Who = &model.Who{Side: model.SideSetup, Reason: "A webhook is a rule of the cluster. Whoever runs it has to repair it."}
	r.Next = "renew the certificate of the webhook. Do not delete the webhook first, because then nothing checks what it protects"
	if p.Service.Name != "" && strings.HasPrefix(p.Why, "its Service ") {
		r.Next = fmt.Sprintf("repair %s first. Do not delete the webhook, because then nothing checks what it protects", p.Service)
		if safe(p.Service) {
			r.Check = fmt.Sprintf("kubectl get endpointslices -l kubernetes.io/service-name=%s -n %s", p.Service.Name, p.Service.Namespace)
		}
	}
	return r
}

func certificateRisk(o model.Observation) (Risk, bool) {
	by := analyze.PayloadStrings(o.Payload, "used_by")
	r := Risk{Kind: "certificate", Target: o.Resource, Urgency: Later}
	if e, ok := certificate.Expiring(o); ok {
		if e.Urgent {
			r.Urgency = Urgent
		}
		r.Text = e.Claim
		for _, f := range e.Facts {
			if f.Key == "failed" || f.Key == "message" || f.Key == "issuer" {
				r.Detail += sentence(redact.Scrub(f.Label)) + " "
			}
		}
	} else if expired, notIssued := certificate.Broken(o); (expired || notIssued) && len(by) == 0 {
		// One that a route uses is in the list of what is broken.
		r.Urgency, r.Text = Urgent, certificate.ExpiredClaim(o)
		if notIssued {
			r.Text = "Certificate " + o.Resource.Name + " was never issued, so its Secret has no certificate"
		}
		if s := certificate.Issuer(o); s != "" {
			r.Detail += sentence(redact.Scrub(s)) + " "
		}
	} else {
		return Risk{}, false
	}
	if len(by) > 0 {
		r.Detail += "Used by " + strings.Join(by, ", ") + "."
	} else {
		r.Detail += "No Ingress or Gateway in its namespace uses it, as far as this account can see. Something else can."
	}
	r.Who = &model.Who{Side: model.SideUnclear, Reason: "The certificate can name the wrong issuer, or the issuer can be broken."}
	r.Next = "read why cert-manager does not renew Certificate " + o.Resource.Name
	if _, issued := analyze.PayloadInt64(o.Payload, "seconds_left"); !issued {
		r.Next = "read why cert-manager does not issue Certificate " + o.Resource.Name
	}
	if safe(o.Resource) {
		r.Next += fmt.Sprintf(": kubectl describe certificates.cert-manager.io %s -n %s", o.Resource.Name, o.Resource.Namespace)
		r.Check = fmt.Sprintf("kubectl get certificates.cert-manager.io %s -n %s", o.Resource.Name, o.Resource.Namespace)
	}
	r.ofIssuer(o)
	return r, true
}

// ofIssuer takes the side and the next step from the issuer, when that is the fault.
func (k *Risk) ofIssuer(o model.Observation) {
	issuer, _ := o.Payload["issuer"].(string)
	state, _ := o.Payload["issuer_state"].(string)
	_, issued := analyze.PayloadInt64(o.Payload, "seconds_left")
	shared := strings.HasPrefix(issuer, "clusterissuer/")
	side := func(s model.Side, reason string) { k.Who = &model.Who{Side: s, Reason: reason} }
	switch state {
	case "missing":
		k.Next = fmt.Sprintf("create %s again, or name an issuer that exists in Certificate %s", issuer, o.Resource.Name)
		switch {
		case !shared:
			side(model.SideWorkload, "The Issuer has to be in the namespace of the certificate, and it is not there.")
		case issued:
			side(model.SideSetup, "The ClusterIssuer is shared by the whole cluster. It issued this certificate and is gone now.")
		default:
			k.Next = fmt.Sprintf("name an issuer that exists in Certificate %s, or create %s", o.Resource.Name, issuer)
			side(model.SideUnclear, "The certificate can name the wrong ClusterIssuer, or the ClusterIssuer is missing.")
		}
	case "not-ready":
		k.Next = fmt.Sprintf("repair %s. Then cert-manager tries again by itself", issuer)
		if ref := strings.Split(issuer, "/"); shared && nameRE.MatchString(ref[len(ref)-1]) {
			k.Next += ": kubectl describe clusterissuers.cert-manager.io " + ref[len(ref)-1]
			side(model.SideSetup, "The ClusterIssuer is shared by the whole cluster, and it does not work.")
		} else if len(ref) == 3 && nameRE.MatchString(ref[1]) && nameRE.MatchString(ref[2]) {
			k.Next += ": kubectl describe issuers.cert-manager.io " + ref[2] + " -n " + ref[1]
		}
	case "unread":
		k.Detail += " This account may not read " + issuer + ", so nobody checked whether it exists."
	}
}

var nameRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]*[a-z0-9])?$`)

// safe reports names that can be pasted into a shell.
func safe(r model.ResourceRef) bool {
	return nameRE.MatchString(r.Name) && nameRE.MatchString(r.Namespace)
}

func sentence(s string) string {
	if s = strings.TrimRight(s, ". "); s == "" {
		return ""
	}
	return strings.ToUpper(s[:1]) + s[1:] + "."
}

// addRisks links the risks to what is broken, and leaves out the known ones.
func (r *Result) addRisks(risks []Risk, opt Options) {
	for i := range risks {
		k := &risks[i]
		if k.Webhook == "" {
			continue
		}
		for _, it := range r.Items {
			if strings.Contains(it.Cause, "webhook "+k.Webhook+" does not answer") {
				k.Blocks++
			}
			if k.SameAs == "" && it.isBehind(k.behind) {
				k.SameAs = it.Target.String()
				k.Next = fmt.Sprintf("repair %s first, which is in the list above. Do not delete the webhook, because then nothing checks what it protects", k.SameAs)
			}
		}
	}
	r.Risks = risks
	if opt.State != nil {
		r.Risks, r.KnownRisks = opt.State.freshRisks(risks, opt.Now)
	}
}

// isBehind reports whether the item is one of the objects, or explains one.
func (it Item) isBehind(refs []string) bool {
	return slices.ContainsFunc(refs, func(ref string) bool {
		return it.Target.String() == ref || slices.Contains(it.stands, ref) || slices.Contains(it.AlsoFailing, ref)
	})
}

// freshRisks splits off the risks that were reported before. One that got more
// urgent is new again.
func (s *State) freshRisks(risks []Risk, now time.Time) (out []Risk, known int) {
	out = []Risk{}
	for _, r := range risks {
		k := r.stateKey()
		if _, ok := s.Seen[k]; ok {
			known++
		} else {
			out = append(out, r)
		}
		s.Seen[k] = now
	}
	return out, known
}

// WorthPosting reports whether a chat should hear about this result. A note alone
// is no reason to write to people.
func (r *Result) WorthPosting() bool {
	if len(r.Items) > 0 || r.CaughtUp > 0 || slices.ContainsFunc(r.Restarted, Item.recurring) {
		return true
	}
	for _, k := range r.Risks {
		if k.Urgency != Note {
			return true
		}
	}
	return false
}

func (r *Result) risksHead() string {
	n := fmt.Sprintf("%d risks", len(r.Risks))
	if len(r.Risks) == 1 {
		n = "1 risk"
	}
	return n + ", apart from what is broken"
}

func (k Risk) blocks() string {
	if k.Blocks == 0 {
		return ""
	}
	return fmt.Sprintf(" It already stops %d item(s) of the list above.", k.Blocks)
}

// risks writes the risks below what is broken.
func (r *Result) risks(w io.Writer) {
	if len(r.Risks) > 0 {
		fmt.Fprintf(w, "\n%s:\n", r.risksHead())
	}
	for i, k := range r.Risks {
		if i == maxRisks {
			fmt.Fprintf(w, "\n%d more risk(s), see --format=json\n", len(r.Risks)-i)
			break
		}
		fmt.Fprintf(w, "\n  [%s] %s\n    %s.%s\n    %s\n", k.Urgency, k.Target, k.Text, k.blocks(), k.Detail)
		fmt.Fprintf(w, "    who acts: %s\n    next: %s\n", k.Who.Label(), k.Next)
		if k.Check != "" {
			fmt.Fprintf(w, "    check: %s\n", k.Check)
		}
	}
	if r.KnownRisks > 0 {
		fmt.Fprintf(w, "\n%d known risk(s) not shown\n", r.KnownRisks)
	}
	if len(r.Risks)+r.KnownRisks > 0 {
		fmt.Fprintln(w)
	}
}

func (r *Result) mdRisks(w io.Writer, esc func(string) string) {
	if len(r.Risks) > 0 {
		fmt.Fprintf(w, "### %s\n\n| Urgency | Object | Risk | Who acts | Next |\n|---|---|---|---|---|\n", r.risksHead())
	}
	for i, k := range r.Risks {
		if i == maxRisks {
			fmt.Fprintf(w, "\n%d more risk(s) not shown.\n", len(r.Risks)-i)
			break
		}
		fmt.Fprintf(w, "| %s | %s | %s | %s | %s |\n", k.Urgency, esc(k.Target.String()), esc(k.Text+"."+k.blocks()+" "+k.Detail), esc(k.Who.Label()), esc(k.Next))
	}
	if r.KnownRisks > 0 {
		fmt.Fprintf(w, "\n%d known risk(s) not shown.\n", r.KnownRisks)
	}
	if len(r.Risks)+r.KnownRisks > 0 {
		fmt.Fprintln(w)
	}
}
