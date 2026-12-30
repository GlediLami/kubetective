package scan

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/GlediLami/kubetective/internal/model"
)

// v1.6 knew only broken workloads. The first scan after an upgrade must not post
// what is weeks old, and must not hide it either.
func TestStateFileOfAnOlderVersion(t *testing.T) {
	path := filepath.Join(t.TempDir(), "seen.json")
	seen := now.Add(-10 * time.Minute).Format(time.RFC3339)
	if err := os.WriteFile(path, []byte(`{"seen":{"deployment/prod/api":"`+seen+`"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var old []string
	for i := range 30 {
		old = append(old, kustomization(fmt.Sprintf("k%d", i), "BuildFailed", "kustomize build failed"))
	}
	old = append(old, externalSecret("db", "False", "SecretSyncedError", "2026-09-28T09:00:00Z"))
	typed := []runtime.Object{pod("api-1", of("api"), crashing), guard(), space("policy", nil)}
	scanned := func(more ...string) *Result {
		st, err := LoadState(path)
		if err != nil {
			t.Fatal(err)
		}
		r := newWorld(t, typed, append(old, more...)...).scan(t, &verdicts{}, Options{State: st})
		if err := st.Save(path); err != nil {
			t.Fatal(err)
		}
		return r
	}

	first := scanned()
	if len(first.Items) != 0 || len(first.Risks) != 0 || first.Known != 32 || first.KnownRisks != 1 || first.CaughtUp != 32 {
		t.Errorf("%d items, %d risks, %d known, %d known risks, %d caught up", len(first.Items), len(first.Risks), first.Known, first.KnownRisks, first.CaughtUp)
	}
	if s := textOf(first); !strings.Contains(s, "It found 30, 1 and 1 of them") || !first.WorthPosting() {
		t.Errorf("nobody hears about them: %s", s)
	}
	second := scanned(kustomization("new", "BuildFailed", "kustomize build failed"))
	if got := lines(second); !strings.Contains(got, "kustomization/flux-system/new") || len(second.Items) != 1 || second.CaughtUp != 0 || strings.Contains(textOf(second), "It found") {
		t.Errorf("got %s", got)
	}
}

// The first scan of all has nothing to catch up with.
func TestStateFileThatIsNew(t *testing.T) {
	st, err := LoadState(filepath.Join(t.TempDir(), "none.json"))
	if err != nil {
		t.Fatal(err)
	}
	w := newWorld(t, nil, kustomization("k", "BuildFailed", "kustomize build failed"))
	if r := w.scan(t, &verdicts{}, Options{State: st}); len(r.Items) != 1 || r.CaughtUp != 0 {
		t.Errorf("got %s", lines(r))
	}
	b, err := json.Marshal(st)
	if err != nil || !strings.HasPrefix(string(b), `{"version":2,"seen":{`) {
		t.Errorf("%s, %v", b, err)
	}
}

// A line about one restart must not hide the crash loop that comes after it.
func TestCrashLoopAfterARestartIsNew(t *testing.T) {
	st := &State{Seen: map[string]time.Time{}}
	once := func(p *corev1.Pod) {
		restartedAgo(5*time.Minute, "Error")(p)
		p.Status.ContainerStatuses[0].RestartCount = 1
		p.Status.ContainerStatuses[0].State.Running = &corev1.ContainerStateRunning{StartedAt: ago(4 * time.Minute)}
	}
	first := run(t, &verdicts{}, Options{State: st}, pod("a", once))
	if len(first.Items) != 0 || len(first.Restarted) != 1 || first.Restarted[0].Severity != model.SevInfo {
		t.Errorf("%+v, %+v", first.Items, first.Restarted)
	}
	if again := run(t, &verdicts{}, Options{State: st}, pod("a", once)); len(again.Restarted) != 0 || again.KnownRestarted != 1 {
		t.Errorf("%+v", again.Restarted)
	}
	if r := run(t, &verdicts{}, Options{State: st}, pod("a", crashing)); len(r.Items) != 1 {
		t.Errorf("the crash loop is not reported: %+v", r)
	}
	// A pod of the same workload that fails keeps the item, and the count is right.
	if r := run(t, &verdicts{}, Options{}, pod("a", of("web"), once), pod("b", of("web"), crashing)); summary(r) != "deployment/prod/web 1/2 CrashLoopBackOff" || len(r.Restarted) != 0 {
		t.Errorf("%s, %+v", summary(r), r.Restarted)
	}
}
