package manifest

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

const dep = `apiVersion: apps/v1
kind: Deployment
metadata: {name: api%s}
spec:
  replicas: %d
  template:
    spec:
      containers:
        - name: app
          image: api:%s
          args: ["--token=%s"]
          env: [{name: DB_PASSWORD, value: %s}]
          resources: {limits: {memory: %s}}
`

func text(d Diff) string {
	b, _ := json.Marshal(d.Changes)
	return string(b)
}

func TestCompare(t *testing.T) {
	names := map[string]bool{"api": true}
	base := fmt.Sprintf(dep, "", 2, "1", "s3cret-a", "s3cret-a", "1Gi")
	d := Compare([]byte(base), []byte(fmt.Sprintf(dep, "", 3, "2", "s3cret-b", "s3cret-b", "256Mi")), names, "prod")
	got := text(d)
	for _, want := range []string{`"from":"1Gi"`, `"to":"256Mi"`, `"image_to":"api:2"`, `"env":"DB_PASSWORD"`, `"command or arguments"`, `"field":"replicas","from":"2","to":"3"`} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %s in %s", want, got)
		}
	}
	if strings.Contains(got, "s3cret") || !d.Read || !d.Workload {
		t.Errorf("diff = %+v", d)
	}
	for name, after := range map[string]string{
		"comment only":      "# owner: team a\n" + base,
		"other workload":    base + "---\n" + strings.Replace(base, "name: api", "name: other", 1),
		"another namespace": strings.Replace(base, "{name: api", "{namespace: staging, name: other", 1) + "---\n" + base,
	} {
		if d := Compare([]byte(base), []byte(after), names, "prod"); len(d.Changes) != 0 || !d.Read || !d.Workload {
			t.Errorf("%s: %+v", name, d)
		}
	}
	if d := Compare([]byte(base), []byte("spec: {{ .Values.x }}\n  - bad"), names, "prod"); d.Read {
		t.Error("a template must not read as a comparison")
	}
	if d := Compare(nil, []byte(base), names, "prod"); text(d) != `[{"field":"workload added"}]` {
		t.Errorf("new file: %s", text(d))
	}
}

func TestCompareValues(t *testing.T) {
	a := "image: {repository: shop, tag: 1.2}\nresources: {limits: {memory: 1Gi}}\nauth: {password: hunter2}\n"
	b := "image: {repository: shop, tag: 1.3}\nresources: {limits: {memory: 64Mi}}\nauth: {password: hunter3}\n"
	got := text(Compare([]byte(a), []byte(b), nil, ""))
	for _, want := range []string{`{"field":"value","path":"auth.password"}`, `"field":"memory limit","from":"1Gi","path":"resources.limits.memory","to":"64Mi"`, `"field":"image","image_from":"1.2","image_to":"1.3","path":"image.tag"`} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %s in %s", want, got)
		}
	}
	if strings.Contains(got, "hunter") {
		t.Errorf("a password got into the record: %s", got)
	}
	k := "apiVersion: kustomize.config.k8s.io/v1beta1\nkind: Kustomization\nimages:\n%s  - {name: shop, newTag: \"%d\"}\n"
	if got := text(Compare([]byte(fmt.Sprintf(k, "", 1)), []byte(fmt.Sprintf(k, "", 2)), nil, "")); got != `[{"field":"image","image_from":"1","image_to":"2","path":"images[shop].newTag"}]` {
		t.Errorf("kustomize: %s", got)
	}
	cm := "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: c}\ndata: {KEY: %s}\n"
	if got := text(Compare([]byte(fmt.Sprintf(cm, "topsecret1")), []byte(fmt.Sprintf(cm, "topsecret2")), nil, "")); got != `[{"configmap":"c","field":"config key","key":"KEY"}]` {
		t.Errorf("configmap: %s", got)
	}
}
