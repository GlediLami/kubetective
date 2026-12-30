package gitops

import (
	"context"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/GlediLami/kubetective/internal/model"
)

func TestDeploys(t *testing.T) {
	c := updateClient(
		parse(t, releaseHead+`
status:
  history:
  - {name: shop, namespace: prod, version: 2, chartVersion: 9.9.9, status: failed, lastDeployed: "2026-10-01T11:40:00Z"}
  - {name: shop, namespace: prod, version: 1, chartVersion: 9.9.8, status: superseded, lastDeployed: "2026-09-01T11:40:00Z"}
`),
		parse(t, appHead+`
spec: {destination: {server: "https://kubernetes.default.svc", namespace: prod}}
status:
  history:
  - {revision: abc, deployStartedAt: "2026-10-01T11:30:00Z", deployedAt: "2026-10-01T11:31:00Z", initiatedBy: {username: somebody}}
  - {revision: def, deployedAt: "2026-10-01T11:50:00Z", initiatedBy: {automated: true}}
  - {revision: ghi}
  resources: [{group: apps, kind: Deployment, namespace: prod, name: web}]
`),
		// It deploys to another cluster, so nothing changed here.
		parse(t, strings.Replace(appHead, "name: shop", "name: far", 1)+`
spec: {destination: {server: "https://other.example.com", namespace: prod}}
status: {history: [{revision: abc, deployedAt: "2026-10-01T11:50:00Z"}]}
`))
	list, missed, err := Deploys(context.Background(), c, allServed, "", testNow.Add(-time.Hour), testNow)
	if err != nil || len(missed) > 0 {
		t.Fatal(missed, err)
	}
	var got []string
	web := Workload{ResourceRef: model.ResourceRef{Kind: "deployment", Namespace: "prod", Name: "web"}}
	other := Workload{ResourceRef: model.ResourceRef{Kind: "deployment", Namespace: "prod", Name: "other"}}
	for _, d := range list {
		s := d.Ref.String() + " " + d.Revision + " " + d.Started.Format("15:04") + "-" + d.Finished.Format("15:04") + " " + d.Status
		if d.ByHand {
			s += "by hand"
		}
		if d.Manages(web) {
			s += " web"
		}
		if d.Manages(other) {
			s += " other"
		}
		got = append(got, s)
	}
	sort.Strings(got)
	want := "application/argocd/shop abc 11:30-11:31 by hand web\napplication/argocd/shop def 11:50-11:50  web\nhelmrelease/prod/shop 9.9.9 11:40-11:40 failed"
	if s := strings.Join(got, "\n"); s != want {
		t.Errorf("got\n%s\nwant\n%s", s, want)
	}
}
