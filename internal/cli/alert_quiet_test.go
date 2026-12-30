package cli

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/GlediLami/kubetective/internal/alert"
	"github.com/GlediLami/kubetective/internal/model"
)

const notReadyAlert = "KubePodNotReady"

func on(target string) alert.Single {
	return series(alert.Single{Name: notReadyAlert, Severity: "warning", Since: time.Date(2026, 10, 1, 11, 50, 0, 0, time.UTC),
		Target: model.ResourceRef{Kind: "deployment", Namespace: "prod", Name: target}})
}

// series gives an alert one series, as the parser does.
func series(a alert.Single, more ...alert.Series) alert.Single {
	a.Series = append([]alert.Series{{ID: "1", Since: a.Since}}, more...)
	return a
}

// post is one notification with exactly these alerts.
func (c *chat) post(t *testing.T, alerts ...alert.Single) string {
	t.Helper()
	p := &alert.Payload{Kind: alert.Alertmanager, Alerts: alerts}
	p.Target, p.AlertName = alerts[0].Target, alerts[0].Name
	n := len(c.said)
	if err := c.handle(context.Background(), p); !errors.As(err, new(alert.Left)) && (err != nil) != (c.fail != nil) {
		t.Fatalf("error %v, want %v", err, c.fail)
	}
	return strings.Join(c.said[n:], "\n---\n")
}

// quietChat is a channel that had the full answer about a and b, and all pointers.
// The next alerts come when the server lets a target through again.
func quietChat(t *testing.T) *chat {
	t.Helper()
	c := newChat()
	c.post(t, on("a"), on("b"))
	for i := range maxPointers {
		c.post(t, on(fmt.Sprintf("w-%d", i)))
	}
	c.t = c.t.Add(11 * time.Minute)
	return c
}

func TestQuietPeriodHidesNothingNew(t *testing.T) {
	higher, again, meaning := on("a"), on("a"), on("a")
	higher.Severity = "critical"
	again.Since = again.Since.Add(18 * time.Minute)
	again = series(again)
	second := series(on("a"), alert.Series{ID: "2", Since: again.Since, About: "container proxy"})
	meaning.Name = "CheckoutErrorRate"
	for name, tt := range map[string]struct {
		alerts []alert.Single
		want   []string
	}{
		"another workload":            {[]alert.Single{on("c")}, []string{"deployment/prod/c", "ode node-7 is not ready", "12:00 UTC"}},
		"other workloads":             {[]alert.Single{on("a"), on("c"), on("d")}, []string{"deployment/prod/c", "deployment/prod/d"}},
		"another cause":               {[]alert.Single{on("own")}, []string{"Cause (94%): Missing ConfigMap own"}},
		"a higher severity":           {[]alert.Single{higher}, []string{"deployment/prod/a", "critical", "warning"}},
		"a higher severity, group":    {[]alert.Single{on("b"), higher}, []string{"deployment/prod/a", "critical"}},
		"resolved and firing again":   {[]alert.Single{again}, []string{"deployment/prod/a", "fires again since 12:08 UTC"}},
		"another container":           {[]alert.Single{second}, []string{"KubePodNotReady (container proxy) on deployment/prod/a: one more alert of this name fires since 12:08 UTC"}},
		"again in a group":            {[]alert.Single{on("b"), again}, []string{"deployment/prod/a", "fires again since 12:08 UTC"}},
		"an alert nobody knows":       {[]alert.Single{meaning}, []string{"CheckoutErrorRate on deployment/prod/a", "meaning of this alert is not known"}},
		"nobody knows it, second one": {[]alert.Single{on("a"), meaning}, []string{"CheckoutErrorRate on deployment/prod/a"}},
	} {
		t.Run(name, func(t *testing.T) {
			c := quietChat(t)
			got := c.post(t, tt.alerts...)
			t.Log("\n" + got)
			for _, w := range tt.want {
				if !strings.Contains(got, w) {
					t.Errorf("misses %q:\n%s", w, got)
				}
			}
			// Once is enough.
			if name != "another cause" {
				if got := c.post(t, tt.alerts...); got != "" {
					t.Errorf("said twice:\n%s", got)
				}
			}
		})
	}
}

// The same workload can break in another way while its first cause is quiet.
func TestQuietPeriodOtherCauseOfTheSameWorkload(t *testing.T) {
	c := quietChat(t)
	c.other = map[string]model.Hypothesis{"a": {ID: "x", Category: model.CatMissingConfig, Claim: "Missing ConfigMap a"}}
	if got := c.post(t, on("a")); !strings.Contains(got, "Cause (94%): Missing ConfigMap a") {
		t.Errorf("another cause:\n%s", got)
	}
}

func TestQuietPeriodWorseState(t *testing.T) {
	c := quietChat(t)
	c.severity = model.SevCritical
	if got := c.post(t, on("a")); !strings.Contains(got, "deployment/prod/a") || !strings.Contains(got, "CRITICAL") {
		t.Errorf("a workload that got worse:\n%s", got)
	}
}

// What is known stays quiet, or the limit would be worth nothing.
func TestQuietPeriodIsQuiet(t *testing.T) {
	c := quietChat(t)
	lower := on("b")
	lower.Severity = "info"
	for name, alerts := range map[string][]alert.Single{"one": {on("a")}, "group": {on("a"), on("b")}, "lower": {lower}, "from a pointer": {on("w-3")}} {
		if got := c.post(t, alerts...); got != "" {
			t.Errorf("%s:\n%s", name, got)
		}
	}
}

func TestPointerThatDidNotArriveDoesNotCount(t *testing.T) {
	c := newChat()
	c.post(t, on("a"), on("b"))
	c.fail = errors.New("slack is down")
	for i := range maxPointers + 2 {
		c.post(t, on(fmt.Sprintf("lost-%d", i)))
		c.post(t, on("lost-a"), on("lost-b"))
	}
	c.fail = nil
	for i := range maxPointers {
		got := c.post(t, on(fmt.Sprintf("p-%d", i)))
		if !strings.Contains(got, "Same cause as before") || strings.Contains(got, "only when") != (i == maxPointers-1) {
			t.Fatalf("pointer %d:\n%s", i+1, got)
		}
	}
	// The names of the lost ones were never read either.
	c.fail = errors.New("slack is down")
	c.post(t, on("lost-1"))
	c.fail = nil
	if got := c.post(t, on("lost-1")); !strings.Contains(got, "deployment/prod/lost-1") {
		t.Errorf("a name that was lost:\n%s", got)
	}
}

// A long list is cut. Who is only in "N more" was not named.
func TestEveryWorkloadOfALongListIsNamed(t *testing.T) {
	c := newChat()
	var alerts []alert.Single
	for i := range 24 {
		alerts = append(alerts, on(fmt.Sprintf("w-%02d", i)))
	}
	got := c.post(t, alerts...)
	for _, a := range alerts {
		if !strings.Contains(got, a.Target.String()) {
			t.Errorf("%s is not named:\n%s", a.Target, got)
		}
	}
}

// What is behind a known cause can be news.
func TestQuietPeriodNamesWhatIsBehind(t *testing.T) {
	c := newChat()
	svc := func(n string) alert.Single { return on("svc-" + n) }
	c.post(t, svc("a"), svc("b"))
	for i := range maxPointers {
		c.post(t, svc(fmt.Sprint(i)))
	}
	c.t = c.t.Add(time.Minute)
	got := c.post(t, svc("a"), on("own-db"))
	if !strings.Contains(got, "deployment/prod/own-db") || !strings.Contains(got, "Missing ConfigMap own-db") {
		t.Errorf("the thing behind it:\n%s", got)
	}
	if got = c.post(t, svc("a"), on("own-db")); got != "" {
		t.Errorf("said twice:\n%s", got)
	}
}

// Different alerts of one broken workload come one after the other. The server
// lets them through, because each could have another cause.
func TestOtherAlertsOfAWorkloadThatWasJustNamed(t *testing.T) {
	c := newChat()
	c.post(t, on("a"))
	next := on("a")
	next.Name = "KubeDeploymentReplicasMismatch"
	if got := c.post(t, next); got != "" {
		t.Errorf("the same fault twice:\n%s", got)
	}
}

// The text for one target has the name of one alert, so the others need a line.
func TestPointerNamesTheOtherAlertsOfTheTarget(t *testing.T) {
	c := newChat()
	other, nowhere := on("b"), alert.Single{Name: "Watchdog"}
	other.Name = "CheckoutErrorRate"
	c.post(t, on("a"))
	got := c.post(t, on("b"), other, nowhere)
	for _, want := range []string{"KubePodNotReady is firing.\n", "Also firing: CheckoutErrorRate on deployment/prod/b: the meaning of this alert is not known", "Also firing: Watchdog: it names no Kubernetes target"} {
		if !strings.Contains(got, want) {
			t.Errorf("misses %q:\n%s", want, got)
		}
	}
	if got = c.post(t, on("b"), other, nowhere); got != "" {
		t.Errorf("said twice:\n%s", got)
	}
}

// Alertmanager with max_alerts cuts alerts off and says how many. Nobody knows what
// they are, so no answer is without them, also in the quiet period.
func TestAlertsThatTheSenderLeftOut(t *testing.T) {
	const left = "The sender left 40 more alert(s) out, so nothing is known about them."
	c := quietChat(t)
	for name, alerts := range map[string][]alert.Single{"known": {on("a")}, "new": {on("c")}, "another cause": {on("own")}, "no cause": {on("fine")}, "a group": {on("a"), on("b")}} {
		p := &alert.Payload{Kind: alert.Alertmanager, Alerts: alerts, Truncated: 40, Before: 2}
		p.Target, p.AlertName = alerts[0].Target, alerts[0].Name
		n := len(c.said)
		if err := c.handle(context.Background(), p); err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(c.said[n:], "\n"); strings.Count(got, left) != 1 || strings.Count(got, "2 more alert(s) of this notification were investigated a moment ago.") != 1 {
			t.Errorf("%s:\n%s", name, got)
		}
	}
}

// Two disks of one node are two alerts with one name. The first one never ended.
func TestSecondDiskOfANode(t *testing.T) {
	at := time.Date(2026, 10, 1, 11, 50, 0, 0, time.UTC)
	disk := func(id, mount string, since time.Time) alert.Single {
		return alert.Single{Name: "NodeFilesystemAlmostOutOfSpace", Severity: "warning", Since: since, Target: model.ResourceRef{Kind: "node", Name: "node-7"},
			Series: []alert.Series{{ID: id, Since: since, About: mount}}}
	}
	for name, second := range map[string]alert.Single{"with labels": disk("2", "mountpoint /data", at.Add(8*time.Minute)), "at the same time": disk("2", "mountpoint /data", at), "without": disk("", "", at.Add(8*time.Minute))} {
		c := newChat()
		first := disk("1", "mountpoint /", at)
		if name == "without" {
			first = disk("", "", at)
		}
		if got := c.post(t, first); name != "without" && !strings.Contains(got, "The alert is about mountpoint /\n") {
			t.Errorf("%s, the first one:\n%s", name, got)
		}
		got := c.post(t, second)
		if strings.Contains(got, "resolved") || !strings.Contains(got, "NodeFilesystemAlmostOutOfSpace") || name != "without" && !strings.Contains(got, "(mountpoint /data) on node/node-7: one more alert of this name") {
			t.Errorf("%s:\n%s", name, got)
		}
		if got = c.post(t, second); got != "" {
			t.Errorf("%s, said twice:\n%s", name, got)
		}
	}
}

// The first answer already names every alert of the notification.
func TestAnswerNamesAllAlertsOfTheTarget(t *testing.T) {
	c := newChat()
	other := on("own")
	other.Name = "CheckoutErrorRate"
	if got := c.post(t, on("own"), other); !strings.Contains(got, "Also firing: CheckoutErrorRate on deployment/prod/own: the meaning of this alert is not known") {
		t.Errorf("one alert is missing:\n%s", got)
	}
}
