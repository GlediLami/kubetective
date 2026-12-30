package server

import (
	"fmt"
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

// Every reference has to lead somewhere, a required field has to exist, and each route
// of the server is described. The pages of the console are not part of the API.
func TestOpenAPIIsComplete(t *testing.T) {
	var doc map[string]any
	if err := yaml.Unmarshal(docs.OpenAPI, &doc); err != nil {
		t.Fatal(err)
	}
	refs := 0
	var walk func(path string, v any)
	walk = func(path string, v any) {
		switch v := v.(type) {
		case []any:
			for i, x := range v {
				walk(fmt.Sprintf("%s/%d", path, i), x)
			}
		case map[string]any:
			if ref, ok := v["$ref"].(string); ok {
				refs++
				var at any = doc
				for _, k := range strings.Split(strings.TrimPrefix(ref, "#/"), "/") {
					m, _ := at.(map[string]any)
					at = m[k]
				}
				if at == nil {
					t.Errorf("%s: %s leads nowhere", path, ref)
				}
			}
			props, ok := v["properties"].(map[string]any)
			required, _ := v["required"].([]any)
			for _, r := range required {
				if name, _ := r.(string); ok && props[name] == nil {
					t.Errorf("%s: the required field %v is not described", path, r)
				}
			}
			for k, x := range v {
				walk(path+"/"+k, x)
			}
		}
	}
	walk("", doc)
	if refs < 20 {
		t.Errorf("%d references", refs)
	}

	src, err := os.ReadFile("rest.go")
	if err != nil {
		t.Fatal(err)
	}
	paths, _ := doc["paths"].(map[string]any)
	routes := regexp.MustCompile(`mux\.Handle(?:Func)?\("(GET|POST) (/[^"]+)", (.*)`).FindAllStringSubmatch(string(src), -1)
	if len(routes) < 8 {
		t.Fatalf("%d routes", len(routes))
	}
	for _, r := range routes {
		if p, _ := paths[r[2]].(map[string]any); p[strings.ToLower(r[1])] == nil && !strings.Contains(strings.ToLower(r[3]), "console") {
			t.Errorf("%s %s is not described", r[1], r[2])
		}
	}
}
