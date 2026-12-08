package bounded_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strings"
	"testing"
)

// Every Go block in the README's "Designing with bounded" section is the
// code of an example in example_test.go, so the README shows code that
// compiles and runs as its example does.
func TestTheReadmeExamplesMatchTheExampleFunctions(t *testing.T) {
	readme, err := os.ReadFile("../README.md")
	if err != nil {
		t.Fatal(err)
	}
	section := string(readme)
	start := strings.Index(section, "\n## Designing with bounded\n")
	end := strings.Index(section, "\n### Handling dynamic input\n")
	if start < 0 || end < start {
		t.Fatal("the README has no Designing with bounded section")
	}
	section = section[start:end]

	src, err := os.ReadFile("example_test.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "example_test.go", src, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	examples := map[string]string{}
	for _, d := range file.Decls {
		if f, ok := d.(*ast.FuncDecl); ok && strings.HasPrefix(f.Name.Name, "Example") {
			body := string(src[fset.Position(f.Body.Lbrace).Offset+1 : fset.Position(f.Body.Rbrace).Offset])
			examples[exampleOf(body)] = f.Name.Name
		}
	}

	blocks := strings.Split(section, "```go\n")[1:]
	if len(blocks) == 0 {
		t.Fatal("the section has no Go blocks")
	}
	for _, b := range blocks {
		code, _, _ := strings.Cut(b, "```")
		if _, ok := examples[readmeExampleOf(code)]; !ok {
			t.Errorf("no example in example_test.go matches this README block:\n%s", code)
		}
	}
}

// exampleOf is an example function's body as the README writes it, as
// codeOf gives it.
func exampleOf(body string) string {
	var lines []string
	for _, line := range strings.Split(body, "\n") {
		lines = append(lines, strings.TrimPrefix(line, "\t"))
	}
	return codeOf(strings.Join(lines, "\n"))
}

// readmeExampleOf is a README block as codeOf gives it.
func readmeExampleOf(block string) string { return codeOf(block) }

// codeOf is Go source without its comments or blank lines, each line
// trimmed: the README notes output and asides in comments where an example
// function has an Output block.
func codeOf(src string) string {
	var code []string
	for _, line := range strings.Split(src, "\n") {
		if i := strings.Index(line, "//"); i >= 0 {
			line = line[:i]
		}
		if line = strings.TrimSpace(line); line != "" {
			code = append(code, line)
		}
	}
	return strings.Join(code, "\n")
}
