package kubernetes

import "testing"

func TestMentions(t *testing.T) {
	for _, tc := range []struct {
		text  string
		loose bool
		want  bool
	}{
		{"http://back:8080/x", false, true},
		{"http://back/x", false, true},
		{"postgres://u:p@back/app", false, true},
		{"back:5432", false, true},
		{"back.prod.svc.cluster.local", false, true},
		{"back.prod:80", false, true},
		{"nc -z back 5432", true, true},
		{"nc -z back 5432", false, false},
		{"http://back.example.com", true, false},
		{"http://back-office:80", true, false},
		{"http://my-back:80", true, false},
		{"feedback", true, false},
		{"back.staging.svc", true, false},
		{"http://back.example.com http://back:80", false, true},
		{"", true, false},
	} {
		if got := mentions(tc.text, "back", "prod", tc.loose); got != tc.want {
			t.Errorf("mentions(%q, loose=%v) = %v, want %v", tc.text, tc.loose, got, tc.want)
		}
	}
}
