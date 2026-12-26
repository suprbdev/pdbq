package inflect

import (
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"strconv"
	"testing"
)

// TestKinds: Kinds holds every constant of type Kind.
func TestKinds(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "inflect.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	ast.Inspect(file, func(node ast.Node) bool {
		v, ok := node.(*ast.ValueSpec)
		if !ok || len(v.Values) != 1 {
			return true
		}
		if id, ok := v.Type.(*ast.Ident); !ok || id.Name != "Kind" {
			return true
		}
		value, err := strconv.Unquote(v.Values[0].(*ast.BasicLit).Value)
		if err != nil {
			t.Fatal(err)
		}
		n++
		if !slices.Contains(Kinds, Kind(value)) {
			t.Errorf("Kinds lacks %s", v.Names[0].Name)
		}
		return true
	})
	if n != len(Kinds) {
		t.Errorf("%d constants, %d in Kinds", n, len(Kinds))
	}
}
