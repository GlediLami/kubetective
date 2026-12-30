package cli

import (
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/GlediLami/kubetective/internal/model"
)

// A word in one line of a log says nothing about an object that the line does not name.

func TestConfigFileThatIsNotTheReason(t *testing.T) {
	const cannotRead, noKey = "cannot read its config file", "has no key"
	for name, c := range map[string]struct {
		log, says string // says is empty when the file is not the reason
	}{
		"a licence":                     {"INFO loading config from /etc/app/app.yaml\nINFO config loaded\nERROR license check: invalid license key, exiting", ""},
		"a licence, right after it":     {"INFO loading config from /etc/app/app.yaml\nERROR license check: invalid license key, exiting", ""},
		"a duplicate key in SQL":        {"INFO using config /etc/app/app.yaml\nERROR migration 14 failed: duplicate key value violates unique constraint \"users_pkey\"", ""},
		"a place in SQL":                {"INFO using config /etc/app/app.yaml\nERROR: syntax error at or near \"FOO\" at line 1, column 8", ""},
		"a status":                      {"INFO config file: /etc/app/app.yaml\nINFO connected to queue\nFATAL upstream returned an unexpected status 503", ""},
		"the file is parsed":            {"INFO parsing config file /etc/app/app.yaml\nFATAL worker pool is gone", ""},
		"the syntax is ok":              {"the configuration file /etc/app/app.yaml syntax is ok\nFATAL worker pool is gone", ""},
		"a key that is ignored":         {"WARN unknown key colour in /etc/app/app.yaml, ignored\nFATAL worker pool is gone", ""},
		"a file that is optional":       {"WARN /etc/app/local.yaml not found, using defaults\nFATAL worker pool is gone", ""},
		"a missing file, and more":      {"INFO /etc/app/local.yaml not found\nERROR license check: invalid license key, exiting", ""},
		"a missing file":                {"INFO starting\nERROR open /etc/app/local.yaml: no such file or directory\nfatal: startup failed, exiting", noKey},
		"the next line is the error":    {"error loading /etc/app/app.yaml:\ninvalid character '}' looking for beginning of value", cannotRead},
		"the next line has a place":     {"INFO loading config from /etc/app/app.yaml\nyaml: line 4: did not find expected key", cannotRead},
		"python, the file at the end":   {"Traceback (most recent call last):\n  File \"/app/main.py\", line 3, in <module>\nyaml.scanner.ScannerError: mapping values are not allowed here\n  in \"/etc/app/app.yaml\", line 3, column 5", cannotRead},
		"python, the file at the start": {"INFO loading /etc/app/app.yaml\nTraceback (most recent call last):\n  File \"/app/main.py\", line 3, in <module>\nyaml.scanner.ScannerError: mapping values are not allowed here\n  in \"<unicode string>\", line 3, column 5", cannotRead},
		"unexpected, in the line":       {"unexpected end of /etc/app/app.yaml\nshutting down", cannotRead},
	} {
		t.Run(name, func(t *testing.T) {
			w, cm := configured(crashing("api"), "/etc/app", map[string]string{"app.yaml": "a: 1"})
			res := said(t, append(adds(w, func(*corev1.Pod) {}), cm), map[string]string{"prod/app": c.log}, "deployment", "api")
			claim := topHypothesis(res).Claim
			if c.says != "" {
				wantClaim(t, res, model.CatCrashLoop, c.says)
			} else if strings.Contains(claim, cannotRead) || strings.Contains(claim, noKey) || strings.Contains(topAction(res), "settings") {
				t.Errorf("%s\nnext: %s", claim, topAction(res))
			}
		})
	}
}

func TestDeniedWithoutAFile(t *testing.T) {
	for line, file := range map[string]bool{
		"ERROR: permission denied for table users":                              false,
		"ERROR GET /admin/users: permission denied":                             false,
		"error: open /data/app.db: permission denied":                           true,
		"error: open /data/app.db: permission denied\nexiting":                  true,
		"cp: /data/old: permission denied\nERROR quota of the queue is invalid": false,
	} {
		w := crashing("api")
		w.spec.SecurityContext = &corev1.PodSecurityContext{RunAsUser: ptr(int64(1000))}
		res := said(t, released(adds(w, func(*corev1.Pod) {}), func(s *corev1.PodSpec) { s.SecurityContext = nil }), map[string]string{"prod/app": line}, "deployment", "api")
		if got := strings.Contains(topHypothesis(res).Claim, "may not use a file"); got != file {
			t.Errorf("%q: %s", line, topHypothesis(res).Claim)
		}
	}
}

func TestPasswordOfAnotherServer(t *testing.T) {
	const rds = `connection to server at "shop.abc.eu-central-1.rds.amazonaws.com" (10.4.1.9), port 5432 failed: FATAL:  password authentication failed for user "shop"`
	const plain = `FATAL: password authentication failed for user "shop"`
	server := func(name, image, setting string) []runtime.Object {
		w := healthy(name)
		w.spec.Containers[0].Name, w.status.ContainerStatuses[0].Name = "srv", "srv"
		w.spec.Containers[0].Image = image
		w.spec.Containers[0].Env = []corev1.EnvVar{fromSecret(setting, name, "password")}
		return adds(w, func(*corev1.Pod) {})
	}
	redis := server("redis", "redis:7", "REDIS_PASSWORD")
	db := server("orders", "postgres:16", "POSTGRES_PASSWORD")
	db2 := server("billing", "postgres:16", "POSTGRES_PASSWORD")
	other := server("cache", "corp/cache:3", "REDIS_PASSWORD")
	for name, c := range map[string]struct {
		log     string
		calls   []string
		behind  [][]runtime.Object
		says    string // the server that has to be named
		mustNot string
	}{
		"a database outside":                  {rds, []string{"redis"}, [][]runtime.Object{redis}, "", "redis"},
		"outside, and a database inside":      {rds, []string{"orders"}, [][]runtime.Object{db}, "", "orders"},
		"outside, with the name of a service": {strings.Replace(rds, "shop.abc", "orders.abc", 1), []string{"orders"}, [][]runtime.Object{db}, "", "deployment/orders"},
		"pgx":                                 {"failed to connect to `host=db.example.com user=shop database=orders`: failed SASL auth (" + plain + ")", []string{"orders"}, [][]runtime.Object{db}, "", "deployment/orders"},
		"a name that is not in the spec":      {"ERROR connect to ledger-db: pq: password authentication failed for user \"shop\"", []string{"orders"}, [][]runtime.Object{db}, "", "orders"},
		"no host, another kind":               {plain, []string{"redis"}, [][]runtime.Object{redis}, "", "redis"},
		"no host, the kind is not known":      {plain, []string{"cache"}, [][]runtime.Object{other}, "", "cache"},
		"no host, the only database":          {plain, []string{"redis", "orders"}, [][]runtime.Object{redis, db}, "deployment/orders", "redis"},
		"no host, two databases":              {plain, []string{"orders", "billing"}, [][]runtime.Object{db, db2}, "", "orders"},
		"the user has the name of one":        {`FATAL: password authentication failed for user "billing"`, []string{"orders", "billing"}, [][]runtime.Object{db, db2}, "", "orders"},
		"the host is a service":               {strings.Replace(rds, "shop.abc.eu-central-1.rds.amazonaws.com", "orders.prod.svc.cluster.local", 1), []string{"redis", "orders"}, [][]runtime.Object{redis, db}, "deployment/orders", "redis"},
		"redis says it":                       {"redis: WRONGPASS invalid username-password pair or user is disabled.", []string{"redis", "orders"}, [][]runtime.Object{redis, db}, "deployment/redis", "orders"},
	} {
		for state, w := range map[string]workload{"not ready": notReady("shop", nil), "crashes": crashing("shop")} {
			t.Run(name+", "+state, func(t *testing.T) {
				w.spec.Containers[0].Env = []corev1.EnvVar{fromSecret("DB_PASSWORD", "shop-db", "password")}
				for _, s := range c.calls {
					w.spec.Containers[0].Env = append(w.spec.Containers[0].Env, corev1.EnvVar{Name: "HOST_" + strings.ToUpper(s), Value: s})
				}
				objs := adds(w, func(*corev1.Pod) {})
				for _, b := range c.behind {
					objs = append(objs, b...)
				}
				res := said(t, objs, map[string]string{"prod/app": c.log}, "deployment", "shop")
				if topHypothesis(res) == nil && state == "not ready" {
					return // nothing in the line is about a connection
				}
				text := topAction(res)
				if !strings.Contains(c.log, c.mustNot) {
					text += topHypothesis(res).Claim
				}
				if strings.Contains(text, c.mustNot) || strings.Contains(topHypothesis(res).Claim, "service "+strings.TrimPrefix(c.mustNot, "deployment/")+" refuses") {
					t.Errorf("%s has nothing to do with it: %s\n%s", c.mustNot, topHypothesis(res).Claim, topAction(res))
				}
				wantNext(t, res, "password", c.says)
			})
		}
	}
}

func TestOwnPasswordIsForThatServer(t *testing.T) {
	const line = `ERROR connect to db: pq: password authentication failed for user "shop"`
	for name, c := range map[string]struct {
		env  []corev1.EnvVar
		says string
		not  string
	}{
		"only for redis": {[]corev1.EnvVar{fromSecret("REDIS_PASSWORD", "redis", "password")}, "", "REDIS_PASSWORD"},
		"only a token":   {[]corev1.EnvVar{fromSecret("API_TOKEN", "api", "token")}, "", "API_TOKEN"},
		"redis and it":   {[]corev1.EnvVar{fromSecret("REDIS_PASSWORD", "redis", "password"), fromSecret("DB_PASSWORD", "shop", "password")}, "DB_PASSWORD", "REDIS_PASSWORD"},
	} {
		w := notReady("shop", nil, c.env...)
		res := said(t, adds(w, func(*corev1.Pod) {}), map[string]string{"prod/app": line}, "deployment", "shop")
		wantNext(t, res, "password", c.says)
		if strings.Contains(topAction(res), c.not) {
			t.Errorf("%s: %s", name, topAction(res))
		}
	}
}

// A server and a website log the logins of others.
func TestLoginOfSomebodyElse(t *testing.T) {
	for _, c := range []struct{ image, log string }{
		{"postgres:16", `FATAL:  password authentication failed for user "alice"`},
		{"shop:1", "WARN login failed for user bob: invalid password"},
		{"shop:1", "ERROR OIDC authentication failed: state does not match"},
	} {
		w := crashing("shop")
		w.spec.Containers[0].Image = c.image
		res := said(t, adds(w, func(*corev1.Pod) {}), map[string]string{"prod/app": c.log}, "deployment", "shop")
		notNext(t, res, "gets its password")
		notNext(t, res, "compare the password")
	}
}

func TestVersionsInAnotherLine(t *testing.T) {
	for log, want := range map[string]bool{
		"fatal: schema version mismatch: expected 14, found 13":                                                      false,
		"WARN server version 9.6 is not supported\nconnected\nserving\nqueue opened\nfatal: worker pool is gone":     false,
		"ERROR unsupported client version 1.2 from 10.0.0.7":                                                         false,
		"error: client certificate is too old":                                                                       false,
		"Error response from daemon: client version 1.24 is too old. Minimum supported API version is 1.44\nexiting": true,
	} {
		res := said(t, adds(crashing("sync"), func(*corev1.Pod) {}), map[string]string{"prod/app": log}, "deployment", "sync")
		if got := strings.Contains(topAction(res), "set an image for container"); got != want {
			t.Errorf("%q: %s", log, topAction(res))
		}
	}
}
