package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"

	"github.com/GlediLami/kubetective/internal/alert"
	"github.com/GlediLami/kubetective/internal/alertgroup"
	"github.com/GlediLami/kubetective/internal/model"
)

func exporterAlert(name, instance string) string {
	return fmt.Sprintf(`{"status":"firing","labels":{"alertname":%q,"container":"node-exporter","endpoint":"http-metrics","instance":%q,"job":"node-exporter","namespace":"monitoring","pod":"kps-node-exporter-x7k2p","service":"kps-node-exporter"}}`, name, instance)
}

func payloadOf(t *testing.T, alerts ...string) *alert.Payload {
	t.Helper()
	p, err := alert.Parse(alert.Alertmanager, []byte(`{"alerts":[`+strings.Join(alerts, ",")+`]}`))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// machines is a cluster where node-7 has the address 10.0.1.7. The pod of the exporter
// is gone.
func machines(readable bool) alertgroup.Cluster {
	n := goodNode("node-7", nil)
	n.Status.Addresses = []corev1.NodeAddress{{Type: corev1.NodeInternalIP, Address: "10.0.1.7"}}
	return alertgroup.Cluster{
		Nodes: func(context.Context) ([]corev1.Node, bool) {
			if !readable {
				return nil, false
			}
			return []corev1.Node{*n}, true
		},
		Pod: func(context.Context, string, string) (*corev1.Pod, error) { return nil, fmt.Errorf("not found") },
	}
}

// serve answers for the node, and says it when the node is not known.
func TestAnswerToAnExporterAlert(t *testing.T) {
	for name, c := range map[string]struct {
		alerts   []string
		readable bool
		want     []string
	}{
		"the node": {[]string{exporterAlert("NodeFilesystemAlmostOutOfSpace", "10.0.1.7:9100")}, true, []string{"NodeFilesystemAlmostOutOfSpace is firing.\nnode/node-7: "}},
		"a machine outside": {[]string{exporterAlert("NodeClockSkewDetected", "192.168.0.4:9100")}, true,
			[]string{"NodeClockSkewDetected is firing. It was not investigated: it is about a machine, and no node of this cluster has the name or address in its labels."}},
		"no permission": {[]string{exporterAlert("NodeClockSkewDetected", "10.0.1.7:9100")}, false, []string{"the nodes could not be read to find which one it is."}},
		"next to an alert with a target": {[]string{exporterAlert("NodeClockSkewDetected", "192.168.0.4:9100"), podAlert("own")}, true,
			[]string{"KubePodNotReady is firing.\npod/prod/own-abc12-x1: ", "NodeClockSkewDetected is firing. It was not investigated: "}},
		"in a group": {[]string{exporterAlert("NodeClockSkewDetected", "192.168.0.4:9100"), exporterAlert("NodeMemoryHighUtilization", "10.0.1.7:9100"), podAlert("api"), nodeAlert}, true,
			[]string{"4 alerts are firing for 3 targets.", "Maybe explained (1):\n  - NodeMemoryHighUtilization on node/node-7", "  - NodeClockSkewDetected: it is about a machine, and no node of this cluster"}},
	} {
		t.Run(name, func(t *testing.T) {
			ch := newChat()
			ch.cluster = machines(c.readable)
			p := payloadOf(t, c.alerts...)
			if err := ch.handle(context.Background(), p); err != nil {
				t.Fatal(err)
			}
			out := strings.Join(ch.said, "\n")
			for _, w := range c.want {
				if len(ch.said) != 1 || !strings.Contains(out, w) {
					t.Errorf("%d answers, no %q in\n%s", len(ch.said), w, out)
				}
			}
			if strings.Contains(out, "node-exporter") || strings.Contains(out, "10.0.1.7") || strings.Contains(out, "192.168") {
				t.Errorf("the exporter or an address in\n%s", out)
			}
		})
	}
}

// What did not fit into the answer is named like in the notification, because the
// server compares it with the next one.
func TestLeftOutNodesKeepTheirAddress(t *testing.T) {
	asked := payloadOf(t, exporterAlert("NodeClockSkewDetected", "10.0.1.7:9100"), podAlert("api"))
	found := alertgroup.FindNodes(context.Background(), asked, machines(true))
	left := leftOf(asked, found, alert.Left{{Kind: "node", Name: "node-7"}})
	if len(left) != 1 || left[0] != (model.ResourceRef{Kind: "node", Name: "10.0.1.7"}) {
		t.Errorf("%v", left)
	}
}

// The alert command goes the same way, with a real client.
func TestAlertCommandForAnExporterAlert(t *testing.T) {
	isolateAlertEnv(t)
	n := goodNode("node-7", nil)
	n.TypeMeta.Kind, n.TypeMeta.APIVersion = "Node", "v1"
	n.Status.Addresses = []corev1.NodeAddress{{Type: corev1.NodeInternalIP, Address: "10.0.1.7"}}
	rest := apiHandler()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/nodes":
			_ = json.NewEncoder(w).Encode(corev1.NodeList{Items: []corev1.Node{*n}})
		case "/api/v1/nodes/node-7":
			_ = json.NewEncoder(w).Encode(n)
		default:
			rest.ServeHTTP(w, r)
		}
	}))
	defer srv.Close()
	dir := t.TempDir()
	kubeconfig, file := filepath.Join(dir, "kubeconfig"), filepath.Join(dir, "alert.json")
	writeFile(t, kubeconfig, fmt.Sprintf(`{"apiVersion":"v1","kind":"Config","current-context":"test","clusters":[{"name":"c","cluster":{"server":%q}}],"contexts":[{"name":"test","context":{"cluster":"c"}}]}`, srv.URL))
	run := func(instance string) (string, error) {
		if err := os.WriteFile(file, []byte(`{"alerts":[`+exporterAlert("NodeFilesystemSpaceFillingUp", instance)+`]}`), 0o600); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		cmd := newAlertCmd()
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs([]string{"alertmanager", "--file", file, "--kubeconfig", kubeconfig, "-n", "prod"})
		err := cmd.Execute()
		return out.String(), err
	}
	if out, err := run("10.0.1.7:9100"); err != nil || !strings.HasPrefix(out, "node/node-7: ") {
		t.Errorf("%v\n%s", err, out)
	}
	if out, err := run("192.168.0.4:9100"); err == nil || !strings.Contains(err.Error(), "no node of this cluster") {
		t.Errorf("%v\n%s", err, out)
	}
}
