// Package cmd_test checks what Sauti's processes must agree on.
package cmd_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// F-17: the processes share a host at Site A, so no two may listen on the same
// port by default, and the reference names every default. A default is the
// second argument of env.Default when it is a listening address.
func TestDefaultPortsAreUniqueAndDocumented(t *testing.T) {
	reference, err := os.ReadFile("../docs/reference/environment.md")
	if err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob("*/main.go")
	if err != nil {
		t.Fatal(err)
	}
	usedBy := map[string]string{}
	admin := 0
	for _, path := range files {
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) != 2 {
				return true
			}
			variable, addr := literal(call.Args[0]), literal(call.Args[1])
			_, port, err := net.SplitHostPort(addr)
			if err != nil || !strings.HasSuffix(variable, "_ADDR") {
				return true
			}
			if variable == "SAUTI_ADMIN_ADDR" {
				admin++
			}
			who := filepath.Dir(path) + " " + variable
			if other, taken := usedBy[port]; taken {
				t.Errorf("%s and %s both default to port %s", other, who, port)
			}
			usedBy[port] = who
			if !strings.Contains(string(reference), "`"+addr+"`") {
				t.Errorf("%s: docs/reference/environment.md does not name the default %s", who, addr)
			}
			return true
		})
	}
	if admin != 5 {
		t.Errorf("found %d defaults of SAUTI_ADMIN_ADDR, want one for each of the 5 services: %v", admin, usedBy)
	}
}

// literal is the value of a string literal, or "".
func literal(e ast.Expr) string {
	if l, ok := e.(*ast.BasicLit); ok && l.Kind == token.STRING {
		s, _ := strconv.Unquote(l.Value)
		return s
	}
	return ""
}
