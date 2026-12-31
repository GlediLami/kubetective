package server

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/record"
	"github.com/GlediLami/kubetective/internal/scan"
	"github.com/GlediLami/kubetective/pkg/api"
)

func mcpTestServer(t *testing.T) *MCPServer {
	return &MCPServer{
		Inv:   &scriptedInvestigator{res: testResult()},
		Store: record.NewStore(t.TempDir()),
		Replay: func(_ context.Context, _ string, _ model.ResourceRef) (*api.InvestigationResult, error) {
			return testResult(), nil
		},
	}
}
func call(t *testing.T, m *MCPServer, msg string) map[string]any {
	t.Helper()
	out, err := m.HandleMessage([]byte(msg))
	if err != nil {
		t.Fatalf("HandleMessage: %v", err)
	}
	var r map[string]any
	if err := json.Unmarshal(out, &r); err != nil {
		t.Fatalf("response %q: %v", out, err)
	}
	return r
}

func TestMCPInitialize(t *testing.T) {
	r := call(t, mcpTestServer(t), `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{},"clientInfo":{"name":"test"}}}`)
	if r["result"] == nil || r["error"] != nil {
		t.Fatalf("initialize = %+v", r)
	}
	res := r["result"].(map[string]any)
	if res["protocolVersion"] != "2024-11-05" {
		t.Errorf("protocolVersion = %v", res["protocolVersion"])
	}
	info := res["serverInfo"].(map[string]any)
	if info["name"] != "kubetective" {
		t.Errorf("serverInfo = %v", info)
	}
}

func TestMCPToolsList(t *testing.T) {
	r := call(t, mcpTestServer(t), `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	tools := r["result"].(map[string]any)["tools"].([]any)
	names := map[string]bool{}
	for _, tl := range tools {
		names[tl.(map[string]any)["name"].(string)] = true
	}
	for _, want := range []string{"investigate", "replay", "list_incidents", "read_incident", "action_preview", "scan", "upgrade_check"} {
		if !names[want] {
			t.Errorf("tool %q missing", want)
		}
	}
}

func TestMCPToolCallInvestigate(t *testing.T) {
	r := call(t, mcpTestServer(t), `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"investigate","arguments":{"target":"deployment/checkout","namespace":"prod","detail":"full"}}}`)
	content := r["result"].(map[string]any)["content"].([]any)
	text := content[0].(map[string]any)["text"].(string)
	var res struct {
		Incident struct {
			Status string `json:"status"`
			Target struct {
				Name string `json:"name"`
			} `json:"target"`
		} `json:"incident"`
	}
	if err := json.Unmarshal([]byte(text), &res); err != nil {
		t.Fatalf("tool text = %q: %v", text, err)
	}
	if res.Incident.Status != "OOMKILLED" || res.Incident.Target.Name != "checkout" {
		t.Errorf("tool result = %+v", res)
	}
}

func TestMCPToolCallErrors(t *testing.T) {
	// Unknown tool → protocol error -32602.
	r := call(t, mcpTestServer(t), `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"nope"}}`)
	if r["error"] == nil {
		t.Fatalf("unknown tool must error, got %+v", r)
	}
	// Bad target → isError result, not protocol error.
	r = call(t, mcpTestServer(t), `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"investigate","arguments":{"target":"bogus"}}}`)
	res := r["result"].(map[string]any)
	if res["isError"] != true {
		t.Errorf("bad target: isError = %v", res["isError"])
	}
	text := res["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(text, "error") {
		t.Errorf("bad target text = %q", text)
	}
}

func TestMCPNotificationsAndUnknownMethod(t *testing.T) {
	m := mcpTestServer(t)
	// Notifications → no response.
	out, err := m.HandleMessage([]byte(`{"jsonrpc":"2.0","method":"notifications/initialized"}`))
	if err != nil || out != nil {
		t.Fatalf("notification response = %q, %v (want nil)", out, err)
	}
	// Unknown method → -32601.
	r := call(t, m, `{"jsonrpc":"2.0","id":6,"method":"bogus"}`)
	if r["error"].(map[string]any)["code"] != float64(-32601) {
		t.Errorf("unknown method = %+v", r["error"])
	}
	// Malformed JSON → parse error.
	out, _ = m.HandleMessage([]byte(`{not json`))
	var perr map[string]any
	if err := json.Unmarshal(out, &perr); err != nil {
		t.Fatal(err)
	}
	if perr["error"].(map[string]any)["code"] != float64(-32700) {
		t.Errorf("parse error = %+v", perr["error"])
	}
}

func TestMCPListIncidents(t *testing.T) {
	m := mcpTestServer(t)
	inc := &model.Incident{ID: "inc-9", Meta: model.IncidentMeta{Target: "deployment/prod/x"}}
	if _, err := m.Store.Save(inc); err != nil {
		t.Fatal(err)
	}
	r := call(t, m, `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"list_incidents"}}`)
	text := r["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(text, "inc-9") {
		t.Errorf("list = %q", text)
	}
}

func TestMCPReadAndPreviewIncident(t *testing.T) {
	m := mcpTestServer(t)
	inc := &model.Incident{ID: "inc-7", Meta: model.IncidentMeta{Target: "deployment/prod/checkout"}}
	if _, err := m.Store.Save(inc); err != nil {
		t.Fatal(err)
	}
	// read_incident
	r := call(t, m, `{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"read_incident","arguments":{"incident_id":"inc-7"}}}`)
	text := r["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(text, "inc-7") {
		t.Errorf("read = %q", text)
	}
	// action_preview
	r = call(t, m, `{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"action_preview","arguments":{"incident_id":"inc-7"}}}`)
	text = r["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(text, "actions") {
		t.Errorf("preview = %q", text)
	}
}

// An agent picks a tool by its definition alone.
func TestMCPToolDefinitions(t *testing.T) {
	m := mcpTestServer(t)
	specs := m.tools()
	for _, s := range specs {
		if !s.Annotations.ReadOnly || s.Annotations.Destructive {
			t.Errorf("%s: every MCP tool is read-only", s.Name)
		}
		if len(s.Description) < 150 || len(s.Description) > 700 {
			t.Errorf("%s: description has %d characters", s.Name, len(s.Description))
		}
		sibling := false
		for _, o := range specs {
			sibling = sibling || (o.Name != s.Name && strings.Contains(s.Description, o.Name))
		}
		if !sibling {
			t.Errorf("%s: say when to use another tool instead", s.Name)
		}
		for name, p := range s.InputSchema["properties"].(map[string]any) {
			if len(p.(map[string]any)["description"].(string)) < 40 {
				t.Errorf("%s: parameter %s needs a real description", s.Name, name)
			}
		}
	}
	r := call(t, m, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`)
	if r["result"].(map[string]any)["instructions"] == "" {
		t.Error("no instructions for the client")
	}
	r = call(t, m, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"list_incidents"}}`)
	text := r["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"]
	if text != `{"incidents":[]}` {
		t.Errorf("empty store = %v", text)
	}
}

// The default answer is short. A gap and an unclear owner are still in it.
func TestMCPInvestigateIsCompact(t *testing.T) {
	res := testResult()
	res.Hypotheses = []model.Hypothesis{{ID: "memory.checkout", Category: model.CatMemory, Claim: "Container memory limit exceeded",
		Score: &model.ScoreBreakdown{Score: 0.9, Margin: 60, Lines: []model.ScoreLine{
			{Label: "one", Delta: 10}, {Label: "two", Delta: 20}, {Label: "three", Delta: 5}, {Label: "four", Delta: 5},
			{Label: "five", Delta: 5}, {Label: "six", Delta: 5}, {Label: "node is fine", Delta: -2}}}}}
	res.Who = &model.Who{Side: model.SideUnclear, Reason: "No limit was seen.", NotVisible: []string{"nodes"}}
	res.Recommendations = []model.Recommendation{{Action: "raise the memory limit above 1Gi"}}
	res.Check = "kubectl rollout status deployment/checkout -n prod"
	m := mcpTestServer(t)
	m.Inv = &scriptedInvestigator{res: res}

	ask := func(detail string) (string, bool) {
		r := call(t, m, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"investigate","arguments":{"target":"deployment/checkout","namespace":"prod"`+detail+`}}}`)["result"].(map[string]any)
		return r["content"].([]any)[0].(map[string]any)["text"].(string), r["isError"].(bool)
	}
	text, _ := ask("")
	var got compact
	if err := json.Unmarshal([]byte(text), &got); err != nil {
		t.Fatal(err)
	}
	if got.Cause == "" || got.Next == "" || got.Check == "" || got.Who == nil || got.Who.Side != model.SideUnclear || !strings.Contains(got.NotChecked, "nodes") {
		t.Errorf("compact = %s", text)
	}
	if len(got.Facts) != 5 || got.Facts[0] != "two" || got.Facts[4] != "against it: node is fine" {
		t.Errorf("facts = %q", got.Facts)
	}
	if strings.Contains(text, `"hypotheses"`) || !strings.Contains(got.More, "full") {
		t.Errorf("compact = %s", text)
	}
	if text, _ = ask(`,"detail":"full"`); !strings.Contains(text, `"hypotheses"`) {
		t.Errorf("full = %s", text)
	}
	if text, bad := ask(`,"detail":"long"`); !bad || !strings.Contains(text, "long") {
		t.Errorf("a wrong detail: %s", text)
	}
}

// What an MCP client gets goes to a model provider. The owner is in it only when
// the user named the keys.
func TestMCPKeepsTheOwner(t *testing.T) {
	for _, chosen := range []bool{false, true} {
		note := model.Observation{ID: "c", Kind: "resource.contact", Resource: model.ResourceRef{Kind: "namespace", Name: "prod"},
			Payload: map[string]any{"contacts": []any{map[string]any{"key": "contact", "contact": "jane.doe"}}, "chosen": chosen}}
		res := testResult()
		res.Observations = append(res.Observations, note)
		res.Who = &model.Who{Side: model.SideWorkload, Owner: []model.OwnerNote{{Key: "contact", Value: "jane.doe", From: "namespace/prod", Chosen: chosen}}}
		m := mcpTestServer(t)
		m.Inv = &scriptedInvestigator{res: res}
		m.Replay = func(context.Context, string, model.ResourceRef) (*api.InvestigationResult, error) { return res, nil }
		m.Scan = func(context.Context, string) (any, error) {
			return &scan.Result{Items: []scan.Item{{Who: res.Who}}}, nil
		}
		if _, err := m.Store.Save(&model.Incident{ID: "inc-7", Meta: model.IncidentMeta{Target: "deployment/prod/checkout"}, Observations: res.Observations}); err != nil {
			t.Fatal(err)
		}
		for _, tool := range []string{
			`"investigate","arguments":{"target":"deployment/checkout"}`, `"investigate","arguments":{"target":"deployment/checkout","detail":"full"}`,
			`"scan","arguments":{}`, `"replay","arguments":{"incident_id":"inc-7"}`, `"read_incident","arguments":{"incident_id":"inc-7"}`,
		} {
			out, err := m.HandleMessage([]byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":` + tool + `}}`))
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(out), "jane.doe") != chosen {
				t.Errorf("%s: owner shown = %v, want %v:\n%s", tool, !chosen, chosen, out)
			}
		}
		if len(res.Who.Owner) != 1 {
			t.Error("the result itself was changed")
		}
	}
}

func TestCompactResultHasTheHint(t *testing.T) {
	res := testResult()
	text := func() string {
		b, err := json.Marshal(compactResult(res))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	if got := text(); strings.Contains(got, `"hint"`) {
		t.Errorf("a hint without a deploy: %s", got)
	}
	res.EvidenceGaps = append(res.EvidenceGaps, model.EvidenceGap{Category: analyze.GapHint, Expected: "whether app shop changed api",
		Description: analyze.HintPrefix + "app shop deployed 9f2c1a7d 2 minutes before the failure. Nothing shows that it changed api"})
	got := text()
	if !strings.Contains(got, `"hint":"app shop deployed 9f2c1a7d 2 minutes before the failure. Nothing shows that it changed api."`) || strings.Contains(got, "whether app shop") {
		t.Errorf("no hint, or twice: %s", got)
	}
}
