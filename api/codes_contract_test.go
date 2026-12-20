package api

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// Every error code the daemon sends is in a `code` enum of api/openapi.yaml: the one of the error's metadata, or the one of a field error.
// The codes are the string constants named Code* in this package and in the web listener's (internal/rest/provision/auth.go). A new
// code that is not in the enum fails here; add it to the enum, with its status in the description, and run `npm run gen` in web/.
func TestEveryErrorCodeIsInTheOpenAPIEnum(t *testing.T) {
	raw, err := os.ReadFile("openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	inEnum := map[string]bool{}
	var walk func(n *yaml.Node)
	walk = func(n *yaml.Node) {
		if n.Kind == yaml.MappingNode {
			for i := 0; i+1 < len(n.Content); i += 2 {
				k, v := n.Content[i], n.Content[i+1]
				if k.Value == "code" && v.Kind == yaml.MappingNode {
					for j := 0; j+1 < len(v.Content); j += 2 {
						if v.Content[j].Value == "enum" {
							for _, e := range v.Content[j+1].Content {
								inEnum[e.Value] = true
							}
						}
					}
				}
			}
		}
		for _, c := range n.Content {
			walk(c)
		}
	}
	walk(&doc)
	if len(inEnum) < 40 {
		t.Fatalf("found only %d codes in the code enums of the contract: has the schema moved?", len(inEnum))
	}

	codes := map[string]string{} // value -> where it is declared
	for _, dir := range []string{".", filepath.Join("..", "internal", "rest", "provision")} {
		files, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		fset := token.NewFileSet()
		for _, f := range files {
			if strings.HasSuffix(f, "_test.go") {
				continue
			}
			af, err := parser.ParseFile(fset, f, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			for _, d := range af.Decls {
				gd, ok := d.(*ast.GenDecl)
				if !ok || gd.Tok != token.CONST {
					continue
				}
				for _, sp := range gd.Specs {
					vs := sp.(*ast.ValueSpec)
					for i, id := range vs.Names {
						if !strings.HasPrefix(id.Name, "Code") || i >= len(vs.Values) {
							continue
						}
						lit, ok := vs.Values[i].(*ast.BasicLit)
						if !ok || lit.Kind != token.STRING {
							continue
						}
						val, err := strconv.Unquote(lit.Value)
						if err != nil {
							t.Fatal(err)
						}
						codes[val] = f + " " + id.Name
					}
				}
			}
		}
	}
	if len(codes) < 60 {
		t.Fatalf("found only %d code constants: has the naming changed?", len(codes))
	}
	var missing []string
	for v, where := range codes {
		if !inEnum[v] {
			missing = append(missing, v+" ("+where+")")
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Errorf("error codes that no `code` enum of api/openapi.yaml lists:\n  %s", strings.Join(missing, "\n  "))
	}
}
