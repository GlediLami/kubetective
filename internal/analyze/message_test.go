package analyze

import (
	"strings"
	"testing"

	"github.com/GlediLami/kubetective/internal/model"
)

const helmType = `Helm upgrade failed for release newsletter/newsletter with chart podinfo@6.16.0: server-side apply failed for object newsletter/newsletter-podinfo /v1, Kind=Service: Service "newsletter-podinfo" is invalid: spec.type: Unsupported value: "loadbalancer": supported values: "ClusterIP", "ExternalName", "LoadBalancer", "NodePort"`

// The reason stands at the end of an error, behind the words of each layer.
func TestALongMessageKeepsItsEnd(t *testing.T) {
	got := CleanLine(helmType)
	for _, want := range []string{"Helm upgrade failed for release newsletter/newsletter", " … ", `spec.type: Unsupported value: "loadbalancer"`, `"NodePort"`} {
		if !strings.Contains(got, want) {
			t.Errorf("no %s in %s", want, got)
		}
	}
	if n := len([]rune(got)); n > maxMessage {
		t.Errorf("%d characters", n)
	}
	if short := `Service "a" is invalid`; CleanLine(short) != short {
		t.Error("a short message was changed")
	}
	for _, s := range []string{strings.Repeat("x", 900), strings.Repeat("ä ", 900), " " + strings.Repeat("y", 300) + " z"} {
		for _, n := range []int{90, 120, 240} {
			if got := ShortMessage(s, n); len([]rune(got)) > n || !strings.Contains(got, " … ") {
				t.Errorf("%d: %q", n, got)
			}
		}
	}
	// The cut must not hide what a password looks like.
	secret := strings.Repeat("a ", 40) + "password=hunter2hunter2hunter2hunter2 " + strings.Repeat("b ", 100)
	for n := 60; n < 200; n++ {
		if got := ShortMessage(secret, n); strings.Contains(got, "hunter2") {
			t.Fatalf("%d: %s", n, got)
		}
	}
}

func TestFieldOfAnInvalidObject(t *testing.T) {
	for message, want := range map[string][4]string{
		helmType: {"service/newsletter/newsletter-podinfo", "spec.type", `"loadbalancer"`, ""},
		`Helm install failed for release a/b with chart c@1: server-side apply failed for object prod/api apps/v1, Kind=Deployment: Deployment.apps "api" is invalid: spec.template.spec.containers[0].image: Required value`: {"deployment/prod/api", "spec.template.spec.containers[0].image", "", "required"},
		`Service/prod/api dry-run failed (Invalid): Service "api" is invalid: spec.ports[0].port: Invalid value: 99999: must be between 1 and 65535, inclusive`:                                                               {"service/prod/api", "spec.ports[0].port", "99999", ""},
		`Deployment/prod/api dry-run failed (Invalid): Deployment.apps "api" is invalid: spec.selector: Invalid value: v1.LabelSelector{MatchLabels:map[string]string{"a":"b"}}: bad`:                                         {"deployment/prod/api", "spec.selector", "", ""},
		`error when patching: strict decoding error: unknown field "spec.replcas"`:                                                                                                                                            {"", "spec.replcas", "", "unknown"},
		`Service "api" is invalid`: {"", "", "", ""},
	} {
		f := FailedUpdate(model.Observation{Kind: "gitops.update", Payload: map[string]any{"state": "failed", "message": message}})
		object := ""
		if f.Object.Name != "" {
			object = f.Object.String()
		}
		if got := [4]string{object, f.Field, f.Value, f.Detail}; got != want || f.Class != UpdateInvalid {
			t.Errorf("%s\n got %q (%s)\nwant %q", message, got, f.Class, want)
		}
	}
}
