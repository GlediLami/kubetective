package redact

import "testing"

func TestLoopbackAddressKeepsItsHost(t *testing.T) {
	for in, want := range map[string]string{
		"wget http://localhost:8080/health?token=x": "wget http://localhost",
		"wget http://127.0.0.1:9/a":                 "wget http://localhost",
		"wget http://[::1]:9/a":                     "wget http://localhost",
		"wget http://localhost.corp.example/a":      "wget <url>",
		"wget http://127.0.0.1.corp.example/a":      "wget <url>",
		"wget http://me:pw@localhost/a":             "wget <url>",
		"wget http://localhost@corp.example/a":      "wget <url>",
		"wget http://shop.example/a":                "wget <url>",
	} {
		if got := Scrub(in); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
}
