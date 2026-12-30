package who

import (
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/GlediLami/kubetective/internal/model"
)

// categories reads the constants of internal/model, so a new one cannot be
// forgotten here.
func categories(t *testing.T) []model.HypothesisCategory {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), "../model/model.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var out []model.HypothesisCategory
	ast.Inspect(f, func(n ast.Node) bool {
		s, ok := n.(*ast.ValueSpec)
		if !ok || !strings.HasPrefix(s.Names[0].Name, "Cat") || len(s.Values) == 0 {
			return true
		}
		if l, ok := s.Values[0].(*ast.BasicLit); ok {
			v, _ := strconv.Unquote(l.Value)
			out = append(out, model.HypothesisCategory(v))
		}
		return true
	})
	return out
}

func TestEveryCategoryHasARule(t *testing.T) {
	all := categories(t)
	if len(all) < 39 {
		t.Fatalf("found %d categories in internal/model, the parser misses some", len(all))
	}
	for _, c := range all {
		r, ok := rules[c]
		if !ok {
			t.Errorf("category %q has no rule: say in rules.go who has to act, and why", c)
			continue
		}
		if !slices.Contains(model.Sides, r.side) || r.why == "" {
			t.Errorf("category %q needs a known side and a reason, has %q and %q", c, r.side, r.why)
		}
	}
	for c := range rules {
		if !slices.Contains(all, c) {
			t.Errorf("rules.go names %q, which internal/model does not have", c)
		}
	}
}

func TestReasonsAreShortSentences(t *testing.T) {
	for c, r := range rules {
		if !strings.HasSuffix(r.why, ".") || len(r.why) > 140 || strings.ContainsAny(r.why, ";—") {
			t.Errorf("%s: %q", c, r.why)
		}
	}
}
