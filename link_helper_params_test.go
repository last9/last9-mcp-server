package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"testing"
)

const maxFuncParams = 3

// Link helpers grow one case per resource type; this keeps each new case
// inside the AGENTS.md parameter limit instead of widening a shared signature.
func TestLinkHelpersTakeAtMostThreeParameters(t *testing.T) {
	scopes := []struct {
		path     string
		receiver string // empty: every function in the file
	}{
		{"internal/deeplink/get_resource_link.go", ""},
		{"internal/telemetry/traces/traces.go", "traceResultLinker"},
	}
	for _, scope := range scopes {
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, scope.path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		checked := 0
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || (scope.receiver != "" && receiverName(fn) != scope.receiver) {
				continue
			}
			checked++
			if n := countParams(fn.Type.Params); n > maxFuncParams {
				t.Errorf("%s: %s takes %d parameters (AGENTS.md, Functions: at most %d); group them in a struct or receiver",
					fset.Position(fn.Pos()), fn.Name.Name, n, maxFuncParams)
			}
		}
		if checked == 0 {
			t.Errorf("%s: no functions matched receiver %q; update the guard's scope", scope.path, scope.receiver)
		}
	}
}

func TestCountParamsSkipsContextAndVariadic(t *testing.T) {
	cases := map[string]int{
		"func f()":                   0,
		"func f(a, b string, c int)": 3,
		"func f(ctx context.Context, a, b, c int)":       3,
		"func f(a, b, c int, opts ...string)":            3,
		"func f(ctx context.Context, a, b, c, d string)": 4,
	}
	for src, want := range cases {
		file, err := parser.ParseFile(token.NewFileSet(), "p.go", "package p\n"+src+" {}\n", 0)
		if err != nil {
			t.Fatal(err)
		}
		fn := file.Decls[0].(*ast.FuncDecl)
		if got := countParams(fn.Type.Params); got != want {
			t.Errorf("%s: got %d parameters, want %d", src, got, want)
		}
	}
}

func countParams(params *ast.FieldList) int {
	count := 0
	for _, field := range params.List {
		if isContextOrVariadic(field.Type) {
			continue
		}
		count += max(len(field.Names), 1)
	}
	return count
}

func isContextOrVariadic(expr ast.Expr) bool {
	if _, ok := expr.(*ast.Ellipsis); ok {
		return true
	}
	sel, ok := expr.(*ast.SelectorExpr)
	return ok && fmt.Sprint(sel.X) == "context" && sel.Sel.Name == "Context"
}

func receiverName(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return ""
	}
	expr := fn.Recv.List[0].Type
	if star, ok := expr.(*ast.StarExpr); ok {
		expr = star.X
	}
	if ident, ok := expr.(*ast.Ident); ok {
		return ident.Name
	}
	return ""
}
