package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/GlediLami/kubetective/internal/upgrade"
)

func TestUpgradeCheckEndpoint(t *testing.T) {
	s, srv := consoleServer(t)
	post := func(body string) (int, string) {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/upgrade-check", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		resp, out := fetch(t, req)
		return resp.StatusCode, out
	}
	if got, _ := post("{}"); got != http.StatusNotImplemented {
		t.Errorf("without a cluster: status %d, want 501", got)
	}
	var asked UpgradeRequest
	var fail error
	s.UpgradeCheck = func(_ context.Context, req UpgradeRequest) (any, error) {
		asked = req
		return &upgrade.Result{Target: "node/a"}, fail
	}
	if got, out := post(`{"node":"a","selector":"pool=x","to":"1.35"}`); got != http.StatusOK || asked != (UpgradeRequest{"a", "pool=x", "1.35"}) || !strings.Contains(out, `"target":"node/a"`) {
		t.Errorf("status %d, asked %+v, got %s", got, asked, out)
	}
	for _, tc := range []struct {
		err  error
		want int
	}{{fmt.Errorf("%w: no such node", upgrade.ErrInput), http.StatusBadRequest}, {errors.New("down"), http.StatusBadGateway}} {
		fail = tc.err
		if got, _ := post("{}"); got != tc.want {
			t.Errorf("%v: status %d, want %d", tc.err, got, tc.want)
		}
	}
}

func TestMCPUpgradeCheck(t *testing.T) {
	const msg = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"upgrade_check","arguments":{"node":"worker-1"}}}`
	m := mcpTestServer(t)
	if out := fmt.Sprint(call(t, m, msg)); !strings.Contains(out, "needs a live cluster") {
		t.Errorf("without a cluster: %s", out)
	}
	m.UpgradeCheck = func(_ context.Context, req UpgradeRequest) (any, error) {
		return &upgrade.Result{Target: "node/" + req.Node}, nil
	}
	if out := fmt.Sprint(call(t, m, msg)); !strings.Contains(out, "node/worker-1") {
		t.Errorf("got %s", out)
	}
}
