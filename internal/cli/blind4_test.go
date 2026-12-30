package cli

import (
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/report"
)

// The situations of the second blind test for 1.7 (hack/live/blind/fourth), each with
// another case of the same kind and one where the rule must stay silent.

const startupRefused = `Startup probe failed: Get "http://10.0.0.1:8080/healthz": dial tcp 10.0.0.1:8080: connect: connection refused`

// slowStarter runs for up and has a startup probe of 15 minutes.
func slowStarter(up time.Duration) workload {
	w := notReady("search", nil)
	w.age = up + time.Second
	w.spec.Containers[0].StartupProbe = &corev1.Probe{PeriodSeconds: 10, FailureThreshold: 90}
	w.status.ContainerStatuses[0].State = running(false, up)
	return w
}

// rolling sets a Deployment with an older pod that still serves.
func rolling(objs []runtime.Object, updatedAgo time.Duration) []runtime.Object {
	d := objs[0].(*appsv1.Deployment)
	two := int32(1)
	d.Spec.Replicas = &two
	d.Status = appsv1.DeploymentStatus{Replicas: 2, UpdatedReplicas: 1, AvailableReplicas: 1, Conditions: []appsv1.DeploymentCondition{
		{Type: appsv1.DeploymentProgressing, Status: corev1.ConditionTrue, Reason: "ReplicaSetUpdated", LastUpdateTime: ago(updatedAgo)}}}
	return objs
}

func TestPodWithinItsStartupProbeIsStarting(t *testing.T) {
	same := func(*corev1.Pod) {}
	delayed := notReady("search", nil)
	delayed.status.ContainerStatuses[0].State = running(false, 2*time.Minute)
	delayed.spec.Containers[0].ReadinessProbe = &corev1.Probe{InitialDelaySeconds: 300}
	pulling := notReady("search", nil)
	pulling.age = 4 * time.Minute
	pulling.status = corev1.PodStatus{Phase: corev1.PodPending, ContainerStatuses: []corev1.ContainerStatus{{Name: "app", State: waiting("ContainerCreating", "")}}}
	killed := slowStarter(20 * time.Second)
	killed.age, killed.status.ContainerStatuses[0].RestartCount = 16*time.Minute, 1
	broken := slowStarter(20 * time.Second)
	broken.status.ContainerStatuses[0].State = waiting("ImagePullBackOff", "Back-off pulling image")
	refused := event("search-abc12-x1", "Unhealthy", startupRefused, 4)
	for name, c := range map[string]struct {
		objs  []runtime.Object
		start bool
		note  string
	}{
		"13: it loads its index":    {append(rolling(adds(slowStarter(14*time.Second), same), 14*time.Second), refused), true, "Its startup probe gives it 14 minutes more. Until then 1 pod(s) of the old version serve"},
		"minutes later":             {append(adds(slowStarter(10*time.Minute), same), refused), true, "Its startup probe gives it 4 minutes more"},
		"before its first probe":    {adds(delayed, same), true, "Its first readiness probe comes in 2 minutes"},
		"a rollout pulls an image":  {rolling(adds(pulling, same), 4*time.Minute), true, "The progress deadline of its rollout is in 5 minutes"},
		"the time is over":          {append(adds(slowStarter(16*time.Minute), same), refused), false, ""},
		"the kubelet killed it":     {append(adds(killed, same), refused), false, ""},
		"another fault":             {adds(broken, same), false, ""},
		"the rollout has no time":   {rolling(adds(pulling, same), 11*time.Minute), false, ""},
		"no rollout says so either": {adds(pulling, same), false, ""},
	} {
		t.Run(name, func(t *testing.T) {
			res := said(t, c.objs, map[string]string{"prod/app": "loading index 3 of 40"}, "deployment", "search")
			inc := res.Incident
			if !c.start {
				if inc.Status == "STARTING" || inc.Severity == model.SevInfo {
					t.Errorf("%s %s: %s", inc.Status, inc.Severity, inc.Note)
				}
				return
			}
			if inc.Status != "STARTING" || inc.Severity != model.SevInfo || res.Who != nil || len(res.Hypotheses) > 0 || len(res.Findings) > 0 || len(res.Recommendations) > 0 {
				t.Errorf("%s %s, who %+v, %+v", inc.Status, inc.Severity, res.Who, res.Hypotheses)
			}
			if !strings.Contains(inc.Note, c.note) {
				t.Errorf("note = %q", inc.Note)
			}
			r, text := scanOf(t, answerLogs(fake.NewSimpleClientset(c.objs...)), nil)
			if len(r.Items) != 0 || len(r.TooEarly) != 1 {
				t.Errorf("the scan:\n%s", text)
			}
		})
	}
}

// A startup probe is no advice for a container that has one.
func TestNoSecondStartupProbe(t *testing.T) {
	for with, want := range map[bool]string{true: "raise failureThreshold of its startup probe", false: "add a startup probe"} {
		w := slowStarter(16 * time.Minute)
		if !with {
			w.spec.Containers[0].StartupProbe = nil
		}
		res := said(t, append(adds(w, func(*corev1.Pod) {}), event("search-abc12-x1", "Unhealthy", strings.Replace(startupRefused, "Startup", "Liveness", 1), 90)), nil, "deployment", "search")
		if got := topAction(res); !strings.Contains(got, want) {
			t.Errorf("startup probe %v: %s", with, got)
		}
	}
}

// unplaced waits for a node, and no condition says that a scheduler saw it.
func unplaced(age time.Duration, scheduler string) []runtime.Object {
	w := healthy("bookings")
	w.age = age
	w.spec.SchedulerName = scheduler
	w.status = corev1.PodStatus{Phase: corev1.PodPending}
	return adds(w, func(p *corev1.Pod) { p.Spec.NodeName, p.Status.StartTime = "", nil })
}

func controlPlanePod(name string, ready corev1.ConditionStatus) *corev1.Pod {
	return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "kube-system", Name: name + "-cp", Labels: map[string]string{"component": name}},
		Status: corev1.PodStatus{Phase: corev1.PodRunning, Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: ready}}}}
}

func TestPodThatNoSchedulerHasSeen(t *testing.T) {
	api := controlPlanePod("kube-apiserver", corev1.ConditionTrue)
	for name, c := range map[string]struct {
		objs  []runtime.Object
		side  model.Side
		claim string
		next  string
	}{
		"06: the scheduler is gone": {append(unplaced(2*time.Minute, "default-scheduler"), api), model.SidePlatform, "no pod of kube-scheduler is there", "start kube-scheduler again"},
		"it crashes":                {append(unplaced(2*time.Minute, ""), api, controlPlanePod("kube-scheduler", corev1.ConditionFalse)), model.SidePlatform, "Its pod kube-scheduler-cp in kube-system is not ready", "kubectl logs -n kube-system -l component=kube-scheduler"},
		"a managed cluster":         {unplaced(5*time.Minute, "default-scheduler"), model.SidePlatform, "asks for the scheduler default-scheduler, and that one has not reacted for 5 minutes", "ask who runs the control plane"},
		"another scheduler":         {append(unplaced(5*time.Minute, "volcano"), api), model.SideUnclear, "asks for the scheduler volcano", "check that the scheduler volcano runs, or correct schedulerName in deployment/bookings"},
	} {
		t.Run(name, func(t *testing.T) {
			res := said(t, c.objs, nil, "deployment", "bookings")
			wantClaim(t, res, model.CatScheduling, "No scheduler has looked at the pod")
			wantClaim(t, res, model.CatScheduling, c.claim)
			wantNext(t, res, c.next)
			if res.Who.Side != c.side {
				t.Errorf("who = %+v", res.Who)
			}
			if text := res.Who.Reason + topAction(res); strings.Contains(text, "no room") || strings.Contains(text, "add a node") {
				t.Errorf("a claim without a fact: %s", text)
			}
		})
	}
	seen := unplaced(5*time.Minute, "")
	seen[2].(*corev1.Pod).Status.Conditions = []corev1.PodCondition{{Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: "Unschedulable"}}
	full := append(unplaced(5*time.Minute, ""), event("bookings-abc12-x1", "FailedScheduling", "0/1 nodes are available: 1 Insufficient cpu.", 3))
	for name, objs := range map[string][]runtime.Object{"a scheduler set the condition": seen, "a scheduler logged an event": full, "half a minute": unplaced(30*time.Second, "")} {
		res := said(t, objs, nil, "deployment", "bookings")
		for _, h := range res.Hypotheses {
			if strings.Contains(h.Claim, "No scheduler has looked") {
				t.Errorf("%s: %s", name, h.Claim)
			}
		}
	}
}

// portCase is a Service on target in front of a ready pod that declares and probes other ports,
// and a caller with its log.
func portCase(target int, declared []corev1.ContainerPort, probe int, callerLog string) ([]runtime.Object, map[string]string) {
	w := healthy("helpdesk")
	w.spec.Containers[0].Name = "web"
	w.status.ContainerStatuses[0].Name = "web"
	w.spec.Containers[0].Ports = declared
	if probe != 0 {
		w.spec.Containers[0].ReadinessProbe = &corev1.Probe{ProbeHandler: corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{Port: intstr.FromInt32(int32(probe))}}}
	}
	w.status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
	objs := adds(w, func(*corev1.Pod) {})
	svc := objs[3].(*corev1.Service)
	svc.Spec.ClusterIP = "10.96.0.7"
	svc.Spec.Ports = []corev1.ServicePort{{Port: 80, TargetPort: intstr.FromInt32(int32(target))}}
	caller := healthy("mailbot")
	caller.spec.Containers[0].Env = []corev1.EnvVar{{Name: "HELPDESK", Value: "http://helpdesk/"}}
	return append(objs, adds(caller, func(*corev1.Pod) {})...), map[string]string{"prod/app": callerLog, "prod/web": "started"}
}

func TestServiceToAPortWhereNobodyListens(t *testing.T) {
	port := func(name string, n int32) corev1.ContainerPort {
		return corev1.ContainerPort{Name: name, ContainerPort: n}
	}
	const refusal = "wget: can't connect to remote host (10.96.0.7): Connection refused"
	for name, c := range map[string]struct {
		target   int
		declared []corev1.ContainerPort
		probe    int
		log      string
		cause    bool
		says     string // in the claim, or in the hint
	}{
		"11: the containers moved to 3000":   {8080, []corev1.ContainerPort{port("", 3000)}, 3000, "", true, "to port 8080, and nothing seems to listen there. The application seems to listen on port 3000"},
		"the caller is refused":              {8080, []corev1.ContainerPort{port("", 3000)}, 0, refusal, true, "seems to listen on port 3000"},
		"declared, and refused all the same": {8080, []corev1.ContainerPort{port("", 8080)}, 3000, "dial tcp: connect to helpdesk:80: connection refused", true, "seems to listen on port 3000"},
		"only declared":                      {8080, []corev1.ContainerPort{port("", 3000)}, 0, "", false, "port 8080, which no container declares. They declare 3000"},
		"only refused":                       {8080, nil, 0, refusal, false, "the log of mailbot says that the connection to the Service is refused"},
		"only probed":                        {8080, nil, 3000, "", false, "the probe asks port 3000"},
		"the probe asks the health port":     {8080, []corev1.ContainerPort{port("http", 8080), port("health", 9000)}, 9000, "", false, ""},
		"only the metrics port is declared":  {8080, []corev1.ContainerPort{port("metrics", 9090)}, 9090, "", false, ""},
		"the caller got through later":       {8080, []corev1.ContainerPort{port("", 8080)}, 0, refusal + "\nconnected to helpdesk", false, ""},
		"another service refused the caller": {8080, []corev1.ContainerPort{port("", 8080)}, 3000, "dial tcp: connect to billing:80: connection refused", false, ""},
		"everything fits":                    {8080, []corev1.ContainerPort{port("", 8080)}, 8080, "", false, ""},
	} {
		t.Run(name, func(t *testing.T) {
			objs, logs := portCase(c.target, c.declared, c.probe, c.log)
			res := said(t, objs, logs, "service", "helpdesk")
			hints := strings.Join(report.Hints(res), "\n")
			if c.cause {
				wantClaim(t, res, model.CatService, c.says)
				wantNext(t, res, "set targetPort of service/helpdesk to 3000")
				if res.Who.Side != model.SideWorkload || res.Incident.Status != "WRONGPORT" || hints != "" {
					t.Errorf("who %+v, status %s, hints %q", res.Who, res.Incident.Status, hints)
				}
				return
			}
			if len(res.Hypotheses) != 0 || !strings.Contains(hints, c.says) || (c.says == "") != (hints == "") {
				t.Errorf("hints = %q, %+v", hints, res.Hypotheses)
			}
		})
	}
	// The pod says itself that the port is open.
	objs, logs := portCase(8080, []corev1.ContainerPort{port("", 3000)}, 3000, "")
	logs["prod/web"] = "admin on 3000\nlistening on 0.0.0.0:8080"
	if res := said(t, objs, logs, "service", "helpdesk"); len(res.Hypotheses) != 0 {
		t.Errorf("%+v", res.Hypotheses)
	}
}

func TestNameThatNoServiceHas(t *testing.T) {
	service := func(ns, name string) *corev1.Service {
		return &corev1.Service{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name}, Spec: corev1.ServiceSpec{Selector: map[string]string{"app": name}, Ports: []corev1.ServicePort{{Port: 5432}}}}
	}
	start := func(env ...corev1.EnvVar) workload {
		w := blockedInit(6*time.Minute, "sh", "-c", "until nc -z $DB_HOST $DB_PORT; do echo waiting for $DB_HOST:$DB_PORT; sleep 2; done")
		w.spec.InitContainers[0].Env = env
		return w
	}
	host := func(v string) corev1.EnvVar { return corev1.EnvVar{Name: "DB_HOST", Value: v} }
	fromMap := corev1.EnvVar{Name: "DB_HOST", ValueFrom: &corev1.EnvVarSource{ConfigMapKeyRef: &corev1.ConfigMapKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: "db"}, Key: "host"}}}
	const real = "nc: bad address 'fulfil-db'\nwaiting for fulfil-db:5432\nnc: bad address 'fulfil-db'\nwaiting for fulfil-db:5432"
	for name, c := range map[string]struct {
		w     workload
		log   string
		extra []runtime.Object
		claim string // empty when the rule must stay silent
		next  string
	}{
		"14: the Service was renamed":  {start(host("fulfil-db")), real, []runtime.Object{service("prod", "fulfil-postgres")}, "service fulfil-db does not exist, and this workload needs it. A similar name exists: fulfil-postgres", "correct DB_HOST in deployment/api, which holds the name fulfil-db"},
		"nothing but the wait":         {start(host("ledger")), "waiting for ledger:5432", nil, "service ledger does not exist", "or create the Service ledger"},
		"nslookup, from a ConfigMap":   {start(fromMap), "nslookup: can't resolve 'fulfil-db'", []runtime.Object{&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: "prod", Name: "db"}, Data: map[string]string{"host": "fulfil-db"}}}, "service fulfil-db does not exist", "correct host in ConfigMap db"},
		"in another namespace":         {start(host("pg.data.svc.cluster.local")), "nc: bad address 'pg.data.svc.cluster.local'", []runtime.Object{service("data", "pg-main")}, "service pg does not exist, and this workload needs it. A similar name exists: pg-main", "correct DB_HOST"},
		"the Service exists":           {start(), "nc: bad address 'fulfil-db'", []runtime.Object{service("prod", "fulfil-db")}, "", ""},
		"a name outside":               {start(host("db.example.com")), "nc: bad address 'db.example.com'", nil, "", ""},
		"two parts, and no namespace":  {start(host("db.corp")), "nc: bad address 'db.corp'", nil, "", ""},
		"it waits for something else":  {start(), "waiting for migrations to finish", nil, "", ""},
		"it got through after a while": {start(), "waiting for fulfil-db:5432\nconnected, now loading", nil, "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			res := said(t, append(adds(c.w, func(*corev1.Pod) {}), c.extra...), map[string]string{"prod/wait": c.log}, "deployment", "api")
			if c.claim == "" {
				if top := topHypothesis(res); top == nil || strings.Contains(top.Claim, "does not exist") {
					t.Errorf("%+v", top)
				}
				return
			}
			wantClaim(t, res, model.CatUpstream, c.claim)
			wantNext(t, res, c.next)
		})
	}
	// A pod that crashes over it.
	w := notReady("api", nil, host("fulfil-db"))
	w.status.ContainerStatuses[0] = corev1.ContainerStatus{Name: "app", RestartCount: 4, State: waiting("CrashLoopBackOff", "back-off"), LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, Reason: "Error", FinishedAt: ago(time.Minute)}}}
	res := said(t, adds(w, func(*corev1.Pod) {}), map[string]string{"prod/app": "fatal: dial tcp: lookup fulfil-db on 10.96.0.10:53: no such host"}, "deployment", "api")
	wantClaim(t, res, model.CatUpstream, "service fulfil-db does not exist")
	wantNext(t, res, "correct DB_HOST in deployment/api")
}

func fromSecret(setting, secret, key string) corev1.EnvVar {
	return corev1.EnvVar{Name: setting, ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: secret}, Key: key}}}
}

func TestRefusedPasswordNamesBothSides(t *testing.T) {
	const line = `ERROR connect to reports-db: pq: password authentication failed for user "reports"`
	db := func(env ...corev1.EnvVar) []runtime.Object {
		w := healthy("reports-db")
		w.spec.Containers[0].Name, w.status.ContainerStatuses[0].Name = "pg", "pg"
		w.spec.Containers[0].Env = env
		return adds(w, func(*corev1.Pod) {})
	}
	client := func(env ...corev1.EnvVar) workload {
		return notReady("reports", nil, append(env, corev1.EnvVar{Name: "DB_HOST", Value: "reports-db"})...)
	}
	file := client()
	file.spec.Volumes = []corev1.Volume{{Name: "login", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: "login"}}}}
	file.spec.Containers[0].VolumeMounts = []corev1.VolumeMount{{Name: "login", MountPath: "/etc/login"}}
	for name, c := range map[string]struct {
		w    workload
		db   []runtime.Object
		log  string
		next []string
		not  string
	}{
		"12: both read one key": {client(fromSecret("DB_PASSWORD", "reports-db", "password"), fromSecret("API_TOKEN", "api", "token")), db(fromSecret("POSTGRES_PASSWORD", "reports-db", "password")), line,
			[]string{"deployment/reports takes DB_PASSWORD from key password of Secret reports-db", "deployment/reports-db takes POSTGRES_PASSWORD from key password of Secret reports-db", "still has an older value"}, "API_TOKEN"},
		"two Secrets": {client(fromSecret("DB_PASSWORD", "reports", "pw")), db(fromSecret("POSTGRES_PASSWORD", "reports-db", "password")), line,
			[]string{"key pw of Secret reports,", "key password of Secret reports-db"}, "older value"},
		"from a file":       {file, db(), line, []string{"deployment/reports takes /etc/login from Secret login, and deployment/reports-db has its own"}, ""},
		"nothing names it":  {client(), db(), line, []string{"compare the password that deployment/reports uses with the one of deployment/reports-db"}, "Secret"},
		"two that could be": {client(fromSecret("DB_PASSWORD", "a", "x"), fromSecret("MQ_PASSWORD", "b", "y")), db(), line, []string{"compare the password that deployment/reports uses"}, "Secret"},
		"another failure":   {client(fromSecret("DB_PASSWORD", "reports-db", "password")), db(), "ERROR connect to reports-db: connection refused", nil, "password"},
	} {
		t.Run(name, func(t *testing.T) {
			res := said(t, append(adds(c.w, func(*corev1.Pod) {}), c.db...), map[string]string{"prod/app": c.log}, "deployment", "reports")
			wantNext(t, res, c.next...)
			if c.not != "" {
				notNext(t, res, c.not)
			}
			if res.Who.Side != model.SideUnclear {
				t.Errorf("who = %+v", res.Who)
			}
		})
	}
}

func TestVersionsThatDoNotFit(t *testing.T) {
	const dump = "dumping accounts\npg_dump: error: aborting because of server version mismatch\npg_dump: detail: server version: 17.2; pg_dump version: 15.9"
	const mongo = "fatal: server version 7.0 is not supported by this driver"
	w := crashing("sync")
	w.spec.Containers[0].Image = "sync:1.4"
	for log, want := range map[string]bool{dump: true, mongo: true, "fatal: config version is missing": false} {
		res := said(t, adds(w, func(*corev1.Pod) {}), map[string]string{"prod/app": log}, "deployment", "sync")
		if got := strings.Contains(topAction(res), "set an image for container app of deployment/sync"); got != want {
			t.Errorf("%q: %s", log, topAction(res))
		}
	}
	job := failedCronRun("accounts-backup")
	res := said(t, job, map[string]string{"prod/app": dump}, "cronjob", "accounts-backup")
	wantNext(t, res, "set an image for container app of cronjob/accounts-backup", "busybox:1.36.1", "server version: 17.2; pg_dump version: 15.9")
	notNext(t, res, "create the Job again")
}

// failedCronRun is a CronJob with one Job that failed.
func failedCronRun(name string) []runtime.Object {
	job := name + "-29977510"
	return []runtime.Object{
		&batchv1.CronJob{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "prod", UID: "c", CreationTimestamp: ago(24 * time.Hour)}, Spec: batchv1.CronJobSpec{Schedule: "*/2 * * * *"}},
		&batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: job, Namespace: "prod", UID: "j", CreationTimestamp: ago(4 * time.Minute), OwnerReferences: []metav1.OwnerReference{{Kind: "CronJob", Name: name, UID: "c", Controller: ptr(true)}}},
			Status: batchv1.JobStatus{Failed: 1, Conditions: []batchv1.JobCondition{{Type: batchv1.JobFailed, Status: corev1.ConditionTrue, Reason: "BackoffLimitExceeded", LastTransitionTime: ago(3 * time.Minute)}}}},
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: job + "-x1", Namespace: "prod", CreationTimestamp: ago(4 * time.Minute), Labels: map[string]string{"job-name": job}, OwnerReferences: []metav1.OwnerReference{{Kind: "Job", Name: job, UID: "j", Controller: ptr(true)}}},
			Spec:   corev1.PodSpec{NodeName: "node-a", Containers: []corev1.Container{{Name: "app", Image: "busybox:1.36.1"}}},
			Status: corev1.PodStatus{Phase: corev1.PodFailed, ContainerStatuses: []corev1.ContainerStatus{{Name: "app", State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, Reason: "Error", FinishedAt: ago(3 * time.Minute)}}}}}},
	}
}

func TestKilledFromOutside(t *testing.T) {
	killed := func(change func(*workload)) workload {
		w := healthy("importer")
		w.age = 7 * time.Minute
		w.status.ContainerStatuses[0] = corev1.ContainerStatus{Name: "app", Ready: true, RestartCount: 6, State: running(true, 20*time.Second),
			LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 137, Reason: "Error", StartedAt: ago(time.Minute), FinishedAt: ago(20 * time.Second)}}}
		if change != nil {
			change(&w)
		}
		return w
	}
	inLoop := killed(func(w *workload) {
		w.status.ContainerStatuses[0].Ready, w.status.ContainerStatuses[0].State = false, waiting("CrashLoopBackOff", "back-off")
	})
	limited := killed(func(w *workload) { w.spec.Containers[0].Resources.Limits = amount(corev1.ResourceMemory, "64Mi") })
	other := killed(func(w *workload) { w.status.ContainerStatuses[0].LastTerminationState.Terminated.ExitCode = 1 })
	unhealthy := event("importer-abc12-x1", "Unhealthy", "Liveness probe failed: HTTP probe failed with statuscode: 500", 9)
	for name, c := range map[string]struct {
		w      workload
		log    string
		extra  []runtime.Object
		killed bool
	}{
		"04: ready again":            {killed(nil), "importer listening on 8093", nil, true},
		"in the crash loop":          {inLoop, "importing 4 of 9", nil, true},
		"it has a memory limit":      {limited, "importer listening on 8093", nil, false},
		"its liveness probe fails":   {inLoop, "importer listening on 8093", []runtime.Object{unhealthy}, false},
		"it ends by itself":          {other, "importer listening on 8093", nil, false},
		"its log says what went bad": {inLoop, "fatal: child was killed", nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			res := said(t, append(adds(c.w, func(*corev1.Pod) {}), c.extra...), map[string]string{"prod/app": c.log}, "deployment", "importer")
			top := topHypothesis(res)
			if got := top != nil && strings.Contains(top.Claim, "Something outside of the container most likely kills container app"); got != c.killed {
				t.Fatalf("top = %+v", top)
			}
			if !c.killed {
				notNext(t, res, "journalctl")
				return
			}
			wantNext(t, res, "look on node node-a", "journalctl -k", "deployment/importer")
			notNext(t, res, "kubectl logs")
			if res.Who.Side != model.SideUnclear {
				t.Errorf("who = %+v", res.Who)
			}
		})
	}
}
