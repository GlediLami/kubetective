package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const unreachableKubeconfig = `apiVersion: v1
kind: Config
clusters: [{name: x, cluster: {server: "http://127.0.0.1:1"}}]
contexts: [{name: x, context: {cluster: x, user: x}}]
users: [{name: x, user: {}}]
current-context: x
`

// An MCP client starts the server before anyone knows whether a cluster is
// configured. The server has to answer, and only the live tools may fail.
func TestMCPStartsWithoutACluster(t *testing.T) {
	t.Setenv("KUBETECTIVE_HOME", t.TempDir())
	kubeconfig := filepath.Join(t.TempDir(), "config")
	srv := newMCPServer(kubeconfig, "")

	send := func(msg string) string {
		t.Helper()
		out, err := srv.HandleMessage([]byte(msg))
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	call := func(tool, args string) (text string, isErr bool) {
		t.Helper()
		var res struct {
			Result struct {
				Content []struct{ Text string }
				IsError bool
			}
		}
		raw := send(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"` + tool + `","arguments":` + args + `}}`)
		if err := json.Unmarshal([]byte(raw), &res); err != nil || len(res.Result.Content) == 0 {
			t.Fatalf("bad answer %s: %v", raw, err)
		}
		return res.Result.Content[0].Text, res.Result.IsError
	}

	if out := send(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`); !strings.Contains(out, `"investigate"`) {
		t.Fatalf("tools/list without a cluster: %s", out)
	}
	if text, isErr := call("list_incidents", `{}`); isErr {
		t.Errorf("list_incidents needs no cluster, got %s", text)
	}
	for tool, args := range map[string]string{"scan": `{}`, "investigate": `{"target":"deployment/checkout"}`} {
		text, isErr := call(tool, args)
		if !isErr || !strings.Contains(text, "no cluster connection") || !strings.Contains(text, "KUBECONFIG") {
			t.Errorf("%s should say how to connect, got %s", tool, text)
		}
	}

	// The config appears later: the next call uses it, without a restart.
	if err := os.WriteFile(kubeconfig, []byte(unreachableKubeconfig), 0o600); err != nil {
		t.Fatal(err)
	}
	if text, _ := call("scan", `{}`); strings.Contains(text, "no cluster connection") {
		t.Errorf("scan did not pick up the new kubeconfig: %s", text)
	}
	if srv.ClusterID == "" {
		t.Error("the cluster id is not set after connecting")
	}
}
