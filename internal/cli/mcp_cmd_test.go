package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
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

// An agent that reads about a tool only here must read about all of them.
func TestEveryListOfMCPToolsIsComplete(t *testing.T) {
	t.Setenv("KUBETECTIVE_HOME", t.TempDir())
	out, err := newMCPServer(filepath.Join(t.TempDir(), "config"), "").HandleMessage([]byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	if err != nil {
		t.Fatal(err)
	}
	var res struct {
		Result struct{ Tools []struct{ Name string } }
	}
	if err := json.Unmarshal(out, &res); err != nil || len(res.Result.Tools) < 8 {
		t.Fatalf("%v %s", err, out)
	}
	// Each list is the text from the first to the last tool of one paragraph.
	list := regexp.MustCompile(`(?s)investigate\b.{0,200}?action_preview`)
	places := map[string]string{"kubetective mcp --help": newMCPCmd().Long}
	for _, p := range []string{"skills/kubernetes-incident-investigation/SKILL.md", "docs/api.md", "site/llms.txt", "site/index.html"} {
		b, err := os.ReadFile("../../" + p)
		if err != nil {
			t.Fatal(err)
		}
		places[p] = string(b)
	}
	for name, text := range places {
		found := list.FindString(text)
		if found == "" {
			t.Errorf("%s has no list of the MCP tools", name)
			continue
		}
		for _, tool := range res.Result.Tools {
			if !regexp.MustCompile(`\b` + tool.Name + `\b`).MatchString(found) {
				t.Errorf("%s does not name %s in %q", name, tool.Name, found)
			}
		}
	}
}
