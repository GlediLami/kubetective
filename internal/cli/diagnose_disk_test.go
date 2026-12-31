package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"

	"github.com/GlediLami/kubetective/internal/collect"
	k8scollect "github.com/GlediLami/kubetective/internal/collect/kubernetes"
	promcollect "github.com/GlediLami/kubetective/internal/collect/prometheus"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/recommend"
	"github.com/GlediLami/kubetective/internal/record"
	"github.com/GlediLami/kubetective/internal/redact"
	"github.com/GlediLami/kubetective/pkg/api"
)

// store crashes and has one volume of each sort. Only /data can grow.
func store(image string) workload {
	w := crashing("store")
	w.spec.NodeName = "node-a"
	w.spec.Containers[0].Image = image
	limit := resource.MustParse("64Mi")
	add := func(name, path string, src corev1.VolumeSource) {
		w.spec.Volumes = append(w.spec.Volumes, corev1.Volume{Name: name, VolumeSource: src})
		w.spec.Containers[0].VolumeMounts = append(w.spec.Containers[0].VolumeMounts, corev1.VolumeMount{Name: name, MountPath: path})
	}
	claim := func(n string) corev1.VolumeSource {
		return corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: n}}
	}
	add("data", "/data", claim("store-data"))
	add("cache", "/data/cache", corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{Medium: corev1.StorageMediumMemory, SizeLimit: &limit}})
	add("scratch", "/scratch", corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}})
	add("fixed", "/fixed", claim("store-fixed"))
	return w
}

func onlyData(w workload) workload {
	w.spec.Volumes, w.spec.Containers[0].VolumeMounts = w.spec.Volumes[:1], w.spec.Containers[0].VolumeMounts[:1]
	return w
}

func storage() []runtime.Object {
	yes := true
	var out []runtime.Object
	for name, class := range map[string]string{"store-data": "fast", "store-fixed": "basic"} {
		size := corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("10Gi")}
		out = append(out, &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "prod", CreationTimestamp: ago(time.Hour)},
			Spec:   corev1.PersistentVolumeClaimSpec{StorageClassName: &class, VolumeName: "pv-" + name, Resources: corev1.VolumeResourceRequirements{Requests: size}},
			Status: corev1.PersistentVolumeClaimStatus{Phase: corev1.ClaimBound, Capacity: size}})
	}
	return append(out, &storagev1.StorageClass{ObjectMeta: metav1.ObjectMeta{Name: "fast"}, AllowVolumeExpansion: &yes},
		&storagev1.StorageClass{ObjectMeta: metav1.ObjectMeta{Name: "basic"}}, goodNode("node-a", nil))
}

func diagnoseLog(t *testing.T, w workload, log string, extra ...collect.Collector) *api.InvestigationResult {
	t.Helper()
	c := cluster(storage(), w)
	c.PrependReactor("get", "pods/log", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, &runtime.Unknown{Raw: []byte(log)}, nil
	})
	req := &api.InvestigationRequest{Target: model.ResourceRef{Kind: "deployment", Namespace: "prod", Name: "store"}, Window: api.Since(30 * time.Minute), Scope: api.ScopeOptions{Logs: true}}
	res, err := newEngine(append([]collect.Collector{k8scollect.New(c)}, extra...)...).Investigate(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	writeScenario(t, req, res)
	return res
}

func TestDiskFull(t *testing.T) {
	pg := onlyData(store("postgres:17"))
	for name, tc := range map[string]struct {
		w               workload
		log, claim, say string
		side            model.Side
	}{
		"claim that can grow":         {store("app:1"), "starting\nError: ENOSPC: no space left on device, write '/data/db/0001.log'", "The volume of PersistentVolumeClaim store-data (10Gi) is full", "raise its spec.resources.requests.storage. StorageClass fast allows that", model.SideUnclear},
		"claim that cannot grow":      {store("app:1"), "OSError: [Errno 28] No space left on device: '/fixed/x'", "The volume of PersistentVolumeClaim store-fixed (10Gi) is full", "This one cannot grow, because StorageClass basic does not allow it", model.SideUnclear},
		"volume below another":        {store("app:1"), "write /data/cache/a: no space left on device", "The emptyDir volume cache in memory is full. Its sizeLimit is 64Mi", "raise the sizeLimit of volume cache", model.SideWorkload},
		"emptyDir on the node":        {store("app:1"), "write /scratch/a: no space left on device", "The disk of node node-a is full. The application writes to the emptyDir volume scratch", "find what fills the disk of node node-a", model.SideUnclear},
		"no volume":                   {store("app:1"), "open /var/log/app.log: no space left on device", "The disk of node node-a is full. The application writes to the file system of its container", "Data that has to stay belongs on a PersistentVolumeClaim", model.SideUnclear},
		"no path":                     {store("app:1"), "fatal: no space left on device", "The log does not say on which volume", "find out which path", model.SideUnclear},
		"from one volume to another":  {store("app:1"), "copy /data/a to /scratch/a: no space left on device", "The log does not say on which volume", "find out which path", model.SideUnclear},
		"path that only looks close":  {store("app:1"), "write /database/a: no space left on device", "The application writes to the file system of its container", "", model.SideUnclear},
		"quota":                       {store("app:1"), "write /data/a: disk quota exceeded", "The storage behind PersistentVolumeClaim store-data (10Gi) takes no more, because a quota is used up", "", model.SideUnclear},
		"PostgreSQL server":           {pg, `PANIC:  could not write to file "pg_wal/xlogtemp.29": No space left on device`, "The volume of PersistentVolumeClaim store-data (10Gi) is full", "", model.SideUnclear},
		"client of a PostgreSQL":      {onlyData(store("shop:3")), `psycopg2.errors.DiskFull: could not extend file "base/16384/24599": No space left on device`, "The PostgreSQL server that the application uses has no space left. The disk of this pod is not the problem", "look at the volume of the database server", model.SideUnclear},
		"shared memory of PostgreSQL": {pg, `ERROR:  could not resize shared memory segment "/PostgreSQL.1234" to 8388608 bytes: No space left on device`, "The shared memory of the container (/dev/shm) is full", "mount an emptyDir with medium Memory", model.SideWorkload},
		"MySQL server":                {onlyData(store("mysql:8")), "[ERROR] [MY-000035] [Server] Disk is full writing './binlog.000002' (OS errno 28 - No space left on device)", "The volume of PersistentVolumeClaim store-data (10Gi) is full", "", model.SideUnclear},
		"etcd quota":                  {onlyData(store("registry.k8s.io/etcd:3.5.21-0")), "etcdserver: mvcc: database space exceeded", "The database of etcd has reached its size limit. This is a quota and not a full disk", "A larger disk does not help", model.SideUnclear},
		"client of an etcd":           {store("apiserver:1"), "error: etcdserver: mvcc: database space exceeded", "The etcd that the application writes to", "compact and defragment etcd", model.SideUnclear},
		"file watches":                {store("app:1"), "Error: ENOSPC: System limit for number of file watchers reached, watch '/data'", "The node gives the program no more file watches (inotify). No disk is full", "fs.inotify.max_user_watches", model.SideUnclear},
	} {
		t.Run(name, func(t *testing.T) {
			res := diagnoseLog(t, tc.w, tc.log)
			wantTop(t, res, model.CatStorage, tc.claim)
			if res.Who.Side != tc.side {
				t.Errorf("who = %+v, want %s", res.Who, tc.side)
			}
			if a := advice(t, res); !strings.Contains(a, tc.say) {
				t.Errorf("advice = %s", a)
			}
			if recommend.Check(res) == "" {
				t.Error("no command to check it")
			}
		})
	}
}

// The error of the kernel is not only about disks.
func TestNotAFullDisk(t *testing.T) {
	works := store("app:1")
	works.status = healthy("store").status
	for name, tc := range map[string]struct {
		w   workload
		log string
	}{
		"a pod that works":      {works, "write /data/a: no space left on device, retrying"},
		"semaphores":            {store("app:1"), "FATAL: could not create semaphores: No space left on device"},
		"a table of the kernel": {store("app:1"), "failed to update map: no space left on device"},
		"a cgroup":              {store("app:1"), "mkdir /sys/fs/cgroup/memory/x: no space left on device"},
		"another error with 28": {store("app:1"), "error in line 28 of the config"},
		"a word in a sentence":  {store("app:1"), "checking disk quota of tenant, 40% used\npanic: nil map"},
	} {
		t.Run(name, func(t *testing.T) {
			if top := topHypothesis(diagnoseLog(t, tc.w, tc.log)); top != nil && top.Category == model.CatStorage {
				t.Errorf("blames the disk: %s", top.Claim)
			}
		})
	}
}

// A later line that names another reason takes the blame away from the disk. What
// follows from a full disk, or names nothing, does not.
func TestDiskFullAndThenAnotherError(t *testing.T) {
	const log = "write /data/a: no space left on device\n"
	sure := topHypothesis(diagnoseLog(t, store("app:1"), log)).Score.Score
	for name, later := range map[string]string{
		"a setting":                 "ERROR: cannot parse config: unexpected token",
		"a connection":              "ERROR: could not write to broker: connection refused",
		"a denied file":             "fatal: failed to write /etc/app.conf: permission denied",
		"a setting, then a goodbye": "Error: DB_URL is not set\nfatal: startup failed, exiting",
		"a setting, then the disk":  "Error: DB_URL is not set\nerror: failed to save state",
		"a reason after a start":    "Error: failed to start server: DB_URL is not set",
	} {
		t.Run(name, func(t *testing.T) {
			res := diagnoseLog(t, store("app:1"), log+later)
			wantTop(t, res, model.CatCrashLoop, "")
			if res.Who.Side != model.SideUnclear {
				t.Errorf("who = %+v", res.Who)
			}
			if b, _ := json.Marshal(res.Evidence); !strings.Contains(string(b), "a later error in the log names another reason") {
				t.Errorf("not said: %s", b)
			}
		})
	}
	for name, later := range map[string]string{
		"it cannot save":      "ERROR: failed to save state",
		"the same file":       "ERROR: /data/a failed",
		"it cannot start":     "Error: failed to start server",
		"a server goes down":  "FATAL:  the database system is shutting down",
		"a goodbye":           "fatal: exiting",
		"no error at all":     "listening on :8080",
		"an error of nothing": "Unhandled exception",
	} {
		t.Run(name, func(t *testing.T) {
			res := diagnoseLog(t, store("app:1"), log+later)
			wantTop(t, res, model.CatStorage, "The volume of PersistentVolumeClaim store-data (10Gi) is full")
			if got := topHypothesis(res).Score.Score; got != sure {
				t.Errorf("%.2f, and %.2f without that line", got, sure)
			}
		})
	}
}

// The error before the line is not the last word.
func TestAnotherErrorAndThenDiskFull(t *testing.T) {
	wantTop(t, diagnoseLog(t, store("app:1"), "ERROR: cannot parse config: unexpected token\nwrite /data/a: no space left on device"), model.CatStorage, "store-data")
}

// Only a size in the spec, or a mount that is not there, says whose turn it is.
func TestWhoActsOnAMemoryVolume(t *testing.T) {
	w := store("app:1")
	for i := range w.spec.Volumes {
		if d := w.spec.Volumes[i].EmptyDir; d != nil {
			d.SizeLimit = nil
		}
	}
	res := diagnoseLog(t, w, "write /data/cache/a: no space left on device")
	wantTop(t, res, model.CatStorage, "It has no sizeLimit")
	if a := advice(t, res); res.Who.Side != model.SideUnclear || strings.Contains(a, "raise the sizeLimit") {
		t.Errorf("who = %+v, next = %s", res.Who, a)
	}
}

// A kubelet without space is no problem of the network or of the registry.
func TestKubeletHasNoSpace(t *testing.T) {
	for reason, msg := range map[string]string{
		"FailedCreatePodSandBox": "Failed to create pod sandbox: rpc error: code = Unknown desc = failed to create containerd task: mkdir /run/containerd/x: no space left on device",
		"Failed":                 `Failed to pull image "app:1": rpc error: code = Unknown desc = failed to pull and unpack image: write /var/lib/containerd/ingest/x: no space left on device`,
	} {
		w := healthy("store")
		w.spec.NodeName, w.age = "node-a", 10*time.Minute
		why := "ContainerCreating"
		if reason == "Failed" {
			why = "ErrImagePull"
		}
		w.status = corev1.PodStatus{Phase: corev1.PodPending, ContainerStatuses: []corev1.ContainerStatus{{Name: "app", State: waiting(why, msg)}}}
		c := cluster([]runtime.Object{goodNode("node-a", nil), event("store-abc12-x1", reason, msg, 5)}, w)
		res := diagnose(t, c, "deployment", "store")
		wantTop(t, res, model.CatStorage, "The disk of node node-a is full, so the kubelet cannot start the pod")
		if a := advice(t, res); !strings.Contains(a, "kubetective investigate node/node-a") {
			t.Errorf("advice = %s", a)
		}
	}
}

func prometheus(t *testing.T, used, inodes float64) collect.Collector {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q, v := r.URL.Query().Get("query"), -1.0
		if strings.Contains(q, `persistentvolumeclaim="store-data"`) {
			if v = used; strings.Contains(q, "inodes") {
				v = inodes
			}
		}
		if v < 0 {
			fmt.Fprint(w, `{"status":"success","data":{"resultType":"matrix","result":[]}}`)
			return
		}
		fmt.Fprintf(w, `{"status":"success","data":{"resultType":"matrix","result":[{"metric":{},"values":[[%d,"%g"]]}]}}`, time.Now().Unix(), v)
	}))
	t.Cleanup(srv.Close)
	return promcollect.New(srv.URL)
}

func TestDiskUsageFromPrometheus(t *testing.T) {
	const log = "write /data/a: no space left on device"
	score := func(res *api.InvestigationResult) float64 { return topHypothesis(res).Score.Score }
	plain := diagnoseLog(t, store("app:1"), log)
	full := diagnoseLog(t, store("app:1"), log, prometheus(t, 99.7, 3))
	if b, _ := json.Marshal(full.Evidence); !strings.Contains(string(b), "Prometheus: 100% of the volume was used") || score(full) <= score(plain) {
		t.Errorf("%.2f after %.2f: %s", score(full), score(plain), b)
	}
	wantTop(t, diagnoseLog(t, store("app:1"), log, prometheus(t, 40, 100)), model.CatStorage, "has no inodes left. It holds too many files")
	wantTop(t, diagnoseLog(t, store("app:1"), log, prometheus(t, 95, 3)), model.CatStorage, "store-data (10Gi) is full")
	var roomy *api.InvestigationResult
	t.Run("a volume with room", func(t *testing.T) { roomy = diagnoseLog(t, store("app:1"), log, prometheus(t, 40, 3)) })
	wantTop(t, roomy, model.CatCrashLoop, "")
	if b, _ := json.Marshal(roomy.Evidence); !strings.Contains(string(b), "Prometheus: at most 40% of the volume and 3% of its inodes were used") {
		t.Errorf("not said: %s", b)
	}
	// Without the inodes, too many files can still be the reason.
	part := diagnoseLog(t, store("app:1"), log, prometheus(t, 40, -1))
	wantTop(t, part, model.CatStorage, "store-data (10Gi)")
	if score(part) >= score(plain) {
		t.Errorf("%.2f with much space left, and %.2f without the metric", score(part), score(plain))
	}
	// These limits do not depend on the room that the volume has.
	for image, line := range map[string]string{
		"app:1":                         "Error: ENOSPC: System limit for number of file watchers reached, watch '/data'",
		"app:2":                         "write /data/a: disk quota exceeded",
		"registry.k8s.io/etcd:3.5.21-0": "etcdserver: mvcc: database space exceeded",
	} {
		w := onlyData(store(image))
		if a, b := diagnoseLog(t, w, line), diagnoseLog(t, w, line, prometheus(t, 40, 3)); topHypothesis(b).Category != model.CatStorage || score(a) != score(b) {
			t.Errorf("%s: %+v", line, topHypothesis(b))
		}
	}
	// The measured volume is not the one in the log.
	wantTop(t, diagnoseLog(t, store("app:1"), "write /scratch/a: no space left on device", prometheus(t, 40, 3)), model.CatStorage, "emptyDir volume scratch")
}

// The class is only read for a claim that a log is about.
func TestStorageClassIsReadOnlyWhenNeeded(t *testing.T) {
	for log, want := range map[string]bool{"write /data/a: no space left on device": true, "panic: nil map": false} {
		c := cluster(storage(), onlyData(store("app:1")))
		c.PrependReactor("get", "pods/log", func(k8stesting.Action) (bool, runtime.Object, error) {
			return true, &runtime.Unknown{Raw: []byte(log)}, nil
		})
		if _, err := newEngine(k8scollect.New(c)).Investigate(context.Background(), &api.InvestigationRequest{Target: model.ResourceRef{Kind: "deployment", Namespace: "prod", Name: "store"}, Window: api.Since(time.Hour), Scope: api.ScopeOptions{Logs: true}}); err != nil {
			t.Fatal(err)
		}
		got := false
		for _, a := range c.Actions() {
			got = got || a.GetResource().Resource == "storageclasses"
		}
		if got != want {
			t.Errorf("%q: storage class read = %v", log, got)
		}
	}
}

// A shared record gives the same answer and holds no names.
func TestDiskFullSurvivesRedaction(t *testing.T) {
	for _, log := range []string{"write /data/a: no space left on device", "write /data/cache/a: no space left on device", "write /scratch/a: no space left on device"} {
		res := diagnoseLog(t, store("app:1"), log)
		inc := &model.Incident{Meta: model.IncidentMeta{Target: "deployment/prod/store"}}
		b, _ := json.Marshal(res.Observations)
		if err := json.Unmarshal(b, &inc.Observations); err != nil {
			t.Fatal(err)
		}
		clean, _ := redact.New(redact.Options{}).Incident(inc)
		if b, _ := json.Marshal(clean); strings.Contains(string(b), "store-data") || strings.Contains(string(b), `"scratch"`) {
			t.Errorf("a name is left in %s", b)
		}
		again, err := newEngine(record.NewReplayCollector(clean.Observations)).Investigate(context.Background(), &api.InvestigationRequest{Target: model.ResourceRef{Kind: "pod", Name: "scenario"}})
		if err != nil {
			t.Fatal(err)
		}
		a, b2 := topHypothesis(res), topHypothesis(again)
		if b2 == nil || a.Category != b2.Category || len(a.Evidence) != len(b2.Evidence) {
			t.Errorf("%s: %+v became %+v", log, a, b2)
		}
	}
}

// The guide shows what the program really prints.
func TestGuideShowsTheseReports(t *testing.T) {
	guide, err := os.ReadFile("../../docs/guide.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"disk-claim-full", "node-gpu-gone", "node-of-the-control-plane"} {
		inc, err := record.NewStore("../../scenarios/" + name).Load("record")
		if err != nil {
			t.Fatal(err)
		}
		ref := model.ResourceRef{Kind: "node", Name: "node-a"}
		if name == "disk-claim-full" {
			ref = model.ResourceRef{Kind: "deployment", Namespace: "prod", Name: "store"}
		}
		res, err := newEngine(record.NewReplayCollector(inc.Observations)).Investigate(context.Background(), &api.InvestigationRequest{Target: ref})
		if err != nil {
			t.Fatal(err)
		}
		var b bytes.Buffer
		if err := renderShort(&b, res, nil); err != nil {
			t.Fatal(err)
		}
		_, body, _ := strings.Cut(b.String(), "\n\n")
		body, _, _ = strings.Cut(body, "All the evidence:")
		if !strings.Contains(string(guide), strings.TrimSpace(body)) {
			t.Errorf("docs/guide.md does not show this of %s:\n%s", name, body)
		}
	}
}
