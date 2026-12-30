package redact

import (
	"reflect"
	"testing"
)

func TestCredentials(t *testing.T) {
	for in, want := range map[string]string{
		"git fetch https://deploy:ghp_SuperSecretToken1234@git.example.com/x.git failed": "git fetch https://<redacted>@git.example.com/x.git failed",
		"https://ghp_abc@github.com/a/b":                                       "https://<redacted>@github.com/a/b",
		"dial postgres://app:hunter2@db:5432/app: refused":                     "dial postgres://<redacted>@db:5432/app: refused",
		"redis://:hunter2@cache:6379":                                          "redis://<redacted>@cache:6379",
		"GET https://s3/x?X-Amz-Signature=abc123&X-Amz-Date=1":                 "GET https://s3/x?X-Amz-Signature=<redacted>&X-Amz-Date=1",
		"https://blob/x?sv=1&sig=a%2Fb":                                        "https://blob/x?sv=1&sig=<redacted>",
		"host=db user=app password=hunter2 dbname=x":                           "host=db user=app password=<redacted> dbname=x",
		`DB_PASSWORD="a b" set`:                                                `DB_PASSWORD=<redacted> set`,
		"Authorization: Basic ZGVwbG95OmdocF9TdXBlcg==":                        "Authorization: Basic <redacted>",
		"token glpat-abcdefghijklmnopqrst is expired":                          "token <redacted> is expired",
		"-----BEGIN RSA PRIVATE KEY-----\nabc\n-----END RSA PRIVATE KEY-----":  "<redacted>",
		"-----BEGIN PRIVATE KEY-----\ncut off here":                            "<redacted>",
		"eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0In0.dozjgNryP4J3jVmNHl0w5N_XgL0": "<redacted>",

		`{"user":"app","password":"hunter2","port":5432}`: `{"user":"app","password":"<redacted>","port":5432}`,

		// The rules read these, so they have to stay as they are.
		"ssh://git@github.com/org/repo":                                  "",
		"git@github.com:org/repo.git":                                    "",
		"oci://ghcr.io/org/x@sha256:0123456789abcdef":                    "",
		"registry.example.com/shop/api@sha256:0123":                      "",
		`secret "db" not found`:                                          "",
		`couldn't find key password in Secret prod/db`:                   "",
		"password authentication failed for user \"app\"":                "",
		"missing required env DB_PASSWORD":                               "",
		"Error: secret: db not found, token: expired":                    "",
		"dial tcp 10.0.0.1:5432: connect: connection refused":            "",
		"invalid bearer token":                                           "",
		"https://prometheus.example.com/graph?g0.expr=up&token_type=jwt": "",
		"max_tokens=100 tokens=5":                                        "",
	} {
		if want == "" {
			want = in
		}
		if got := Credentials(in); got != want {
			t.Errorf("%s\ngot  %s\nwant %s", in, got, want)
		}
	}
}

func TestKeyOverSeveralLines(t *testing.T) {
	p := map[string]any{"lines": []string{"start", "-----BEGIN PRIVATE KEY-----", "MIIabc", "-----END PRIVATE KEY-----", "ready"}}
	Payload(p)
	if want := []string{"start", "<redacted>", "<redacted>", "<redacted>", "ready"}; !reflect.DeepEqual(p["lines"], want) {
		t.Errorf("got %q", p["lines"])
	}
}

func TestPayloadIsCopiedWhereItIsShared(t *testing.T) {
	const url = "https://a:b@c"
	labels, lines := map[string]string{"x": url}, []string{"ok", url}
	p := map[string]any{"message": url, "labels": labels, "lines": lines, "n": 1, "list": []any{map[string]any{"message": url}}}
	Payload(p)
	const clean = "https://<redacted>@c"
	want := map[string]any{"message": clean, "labels": map[string]string{"x": clean}, "lines": []string{"ok", clean}, "n": 1, "list": []any{map[string]any{"message": clean}}}
	if !reflect.DeepEqual(p, want) {
		t.Errorf("got %v", p)
	}
	if labels["x"] != url || lines[1] != url {
		t.Error("changed the object that the fact was made from")
	}
}
