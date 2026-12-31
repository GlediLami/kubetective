package analyze

import "testing"

func TestIsService(t *testing.T) {
	for host, want := range map[string]bool{
		"shop": true, "shop.prod": true, "shop.prod.svc": true, "shop.prod.svc.cluster.local": true,
		"shop.test": false, "shop.example.com": false, "shop.prod.example.com": false, "shop-db": false,
	} {
		if IsService(host, "shop", "prod", "prod") != want {
			t.Errorf("%s: want %v", host, want)
		}
	}
	if IsService("shop", "shop", "prod", "test") {
		t.Error("a short name is in the own namespace")
	}
}

func TestRefusedByNamesTheService(t *testing.T) {
	for line, want := range map[string]bool{
		"dial tcp: connect to shop:80: connection refused":             true,
		"dial tcp: connect to shop.example.com:80: connection refused": false,
		"dial tcp: connect to shop.test:80: connection refused":        false,
	} {
		if RefusedBy([]string{line}, "shop", "prod", "10.96.0.7") != want {
			t.Errorf("%s: want %v", line, want)
		}
	}
}

func TestATimestampIsNoHost(t *testing.T) {
	if got := targetOf("2026-12-30T10:15:02Z ERROR connection refused", false); got != "" {
		t.Errorf("target = %q", got)
	}
}
