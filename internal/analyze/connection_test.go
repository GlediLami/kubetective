package analyze

import (
	"testing"

	"github.com/GlediLami/kubetective/internal/model"
)

func TestUnreachedCalls(t *testing.T) {
	pod := model.ResourceRef{Kind: "pod", Namespace: "prod", Name: "a"}
	for _, tc := range []struct {
		target string
		lookup bool
		lines  []any
	}{
		{"203.0.113.25:443", false, []any{"rates: connect to partner 203.0.113.25:443 failed after 5s: i/o timeout"}},
		{"10.0.0.5:5432", false, []any{"dial tcp 10.0.0.5:5432: connect: connection refused"}},
		{"10.0.0.5:5432", false, []any{"Error: connect ECONNREFUSED 10.0.0.5:5432", "    at TCPConnectWrap.afterConnect [as oncomplete] (node:net:1595:16)"}},
		{"db.example.com:5432", false, []any{`2026-01-01 10:11:12 connection to server at "db.example.com" (192.0.2.7), port 5432 failed: timeout expired`}},
		{"api.example.com:443", false, []any{"HTTPSConnectionPool(host='api.example.com', port=443): Max retries exceeded with url: /v1"}},
		{"partner.example.com:443", false, []any{"curl: (28) Failed to connect to partner.example.com port 443 after 5000 ms: Timeout was reached"}},
		{"203.0.113.25", false, []any{"wget: can't connect to remote host (203.0.113.25): Connection timed out"}},
		{"cache:6379", false, []any{"redis.exceptions.ConnectionError: Error 111 connecting to cache:6379. Connection refused.", "loading prices failed"}},
		{"api.example.com", false, []any{"fetch https://api.example.com/v1 failed: connection timed out"}},
		{"<ip>", false, []any{"connect to partner <ip> failed after 5s: i/o timeout"}},
		{"terms.suggest.svc.cluster.local", true, []any{"wget: bad address 'terms.suggest.svc.cluster.local:8080'", "suggest: loading terms failed"}},
		{"db.example.com", true, []any{"dial tcp: lookup db.example.com on 10.96.0.10:53: read udp 10.1.1.1:3->10.96.0.10:53: i/o timeout"}},
		{"db", true, []any{"Error: getaddrinfo EAI_AGAIN db"}},
		{"db", true, []any{"java.net.UnknownHostException: db: Name or service not known"}},
		{"-", false, []any{"dial tcp 127.0.0.1:8080: connect: connection refused"}},
		{"-", false, []any{"dial tcp 10.0.0.5:5432: connect: connection refused", "connected to the database"}},
		{"-", false, []any{"dial tcp 10.0.0.5:5432: connect: connection refused", "fatal: SIGNING_KEY is not set"}},
		{"-", false, []any{"listening on :8080"}},
		// Once at the start, and then it works.
		{"-", false, []any{"dial tcp 10.0.0.5:5432: connect: connection refused", "GET /a 200", "GET /b 200", "GET /c 200"}},
		{"10.0.0.5:5432", false, []any{"dial tcp 10.0.0.5:5432: connect: connection refused", "GET /a 200", "dial tcp 10.0.0.5:5432: connect: connection refused", "GET /b 200", "GET /c 200", "GET /d 200"}},
	} {
		obs := []model.Observation{
			{Kind: "container.waiting", Resource: pod, Payload: map[string]any{"container": "app", "reason": "CrashLoopBackOff"}},
			{Kind: "log.snippet", Resource: pod, Payload: map[string]any{"container": "app", "lines": tc.lines}},
		}
		u, ok := UnreachedCalls(obs)[pod.String()]
		got := u.Target
		if !ok {
			got = "-"
		}
		if got != tc.target || u.Lookup != tc.lookup {
			t.Errorf("%v: %q lookup=%v, want %q %v", tc.lines, got, u.Lookup, tc.target, tc.lookup)
		}
		if len(UnreachedCalls(obs[1:])) != 0 {
			t.Errorf("%v: a pod that works has no failed call", tc.lines)
		}
	}
}
