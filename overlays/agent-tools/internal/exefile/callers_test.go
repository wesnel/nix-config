package exefile_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// No test of the module writes a program with os.WriteFile or os.OpenFile.
// It finds only a literal mode with an execute bit: one held in a constant
// or a variable passes.
func TestTestsWriteProgramsWithWrite(t *testing.T) {
	t.Parallel()
	root := filepath.Join("..", "..")
	read := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && path != root && (d.Name() == "testdata" || strings.HasPrefix(d.Name(), ".")) {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(path, "_test.go") {
			return nil
		}
		read++
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		ast.Inspect(file, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok && writesProgram(call) {
				t.Errorf("%s: write the program with exefile.Write: run as written here it can fail with \"text file busy\"", fset.Position(call.Pos()))
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if read == 0 {
		t.Fatalf("found no tests under %s", root)
	}
}

func TestWritesProgram(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, call string
		want       bool
	}{
		{"WriteFile", `os.WriteFile(path, nil, 0o755)`, true},
		{"OpenFile", `os.OpenFile(path, os.O_CREATE, 0o700)`, true},
		{"os under another name", `fileos.WriteFile(path, nil, 0o755)`, true},
		{"os imported with a dot", `WriteFile(path, nil, 0o755)`, true},
		{"in parentheses", `(os.WriteFile)(path, nil, (0o755))`, true},
		{"mode without an execute bit", `os.WriteFile(path, nil, 0o644)`, false},
		{"mode in a variable", `os.WriteFile(path, nil, mode)`, false},
		{"another function", `exefile.Write(path, nil, 0o755)`, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			expr, err := parser.ParseExpr(c.call)
			if err != nil {
				t.Fatal(err)
			}
			call, ok := expr.(*ast.CallExpr)
			if !ok {
				t.Fatalf("%s is a %T, not a call", c.call, expr)
			}
			if got := writesProgram(call); got != c.want {
				t.Errorf("writesProgram(%s) = %t, want %t", c.call, got, c.want)
			}
		})
	}
}

// writesProgram reports whether call is to a WriteFile or OpenFile with three
// arguments, the last a literal mode that has an execute bit. Any function of
// that name counts, whatever name its file imports os under.
func writesProgram(call *ast.CallExpr) bool {
	var name string
	switch f := ast.Unparen(call.Fun).(type) {
	case *ast.SelectorExpr:
		name = f.Sel.Name
	case *ast.Ident:
		name = f.Name
	}
	if len(call.Args) != 3 || name != "WriteFile" && name != "OpenFile" {
		return false
	}
	lit, ok := ast.Unparen(call.Args[2]).(*ast.BasicLit)
	if !ok {
		return false
	}
	mode, err := strconv.ParseUint(lit.Value, 0, 32)
	return err == nil && mode&0o111 != 0
}
