package server

import (
	"os"
	"testing"

	"sigs.k8s.io/yaml"
)

// Two schemas with one name are valid for most readers, and the last one wins.
func TestOpenAPIHasNoNameTwice(t *testing.T) {
	b, err := os.ReadFile("../../docs/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := yaml.UnmarshalStrict(b, &doc); err != nil {
		t.Error(err)
	}
}
