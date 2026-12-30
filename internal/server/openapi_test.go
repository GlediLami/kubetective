package server

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"

	"github.com/GlediLami/kubetective/docs"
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

// A client that checks the category against the schema must know every one.
func TestOpenAPIHasEveryCategory(t *testing.T) {
	src, err := os.ReadFile("../model/model.go")
	if err != nil {
		t.Fatal(err)
	}
	found := regexp.MustCompile(`HypothesisCategory = "([^"]+)"`).FindAllSubmatch(src, -1)
	if len(found) < 40 {
		t.Fatalf("found %d categories", len(found))
	}
	enum := regexp.MustCompile(`(?m)^    HypothesisCategory:\n      type: string\n      enum: \[(.*)\]`).FindSubmatch(docs.OpenAPI)
	if enum == nil {
		t.Fatal("no enum in docs/openapi.yaml")
	}
	known := strings.Split(string(enum[1]), ", ")
	for _, m := range found {
		if !slices.Contains(known, string(m[1])) {
			t.Errorf("%s is missing in docs/openapi.yaml", m[1])
		}
	}
}
