package kubernetes

import (
	"testing"

	"k8s.io/client-go/rest"
)

func TestSharedAddress(t *testing.T) {
	for host, want := range map[string]bool{
		"https://127.0.0.1:6443": true, "https://127.0.0.2": true, "https://[::1]:6443": true, "127.0.0.1:6443": true,
		"https://0.0.0.0:6550": true, "https://localhost:6443": true, "https://LOCALHOST.:6443": true, "https://prod.localhost:6443": true,
		"https://api.example.com:6443": false, "https://10.0.0.1:6443": false, "https://localhost.example.com": false, "": false,
	} {
		if got := SharedAddress(&rest.Config{Host: host}); got != want {
			t.Errorf("%q: %v", host, got)
		}
	}
	cfg := &rest.Config{Host: "https://api.example.com", TLSClientConfig: rest.TLSClientConfig{ServerName: "prod"}}
	if !SharedAddress(cfg) {
		t.Error("a tls-server-name says that others share the address")
	}
}
