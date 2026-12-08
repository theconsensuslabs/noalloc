package noalloc

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"
)

// readmeStub supplies what one README Go block leaves undeclared: decls is Go
// source added beside the block, and ret is the result of the function a
// block of statements is checked in: error unless set, "none" for none.
type readmeStub struct{ decls, ret string }

// readmeStubs are keyed by the heading a block sits under and its place among
// that heading's Go blocks, counted from 1.
var readmeStubs = map[string]readmeStub{
	"# noalloc#1": {decls: "type Counter struct{ counts map[string]int }"},
	"### FreeList#1": {decls: "type builder struct{ strings.Builder }\n" +
		"func (b *builder) Fits() bool { return b.Cap() <= 4<<10 }"},
	"### Handling dynamic input#1": {decls: "type page struct{ region bounded.Region; out bounded.Buf }\n" +
		"func (*page) next() bool { return false }\n" +
		"func (*page) writeRow(*bounded.Buf) {}\n" +
		"var errBusy error"},
	"## Encoding and decoding JSON#1": {decls: "var (mem []byte; out io.Writer; reply replyType; errReply error)\n" +
		"type replyType struct{}\n" +
		"func (replyType) WriteJSON(*json.Writer) {}"},
	"## Encoding and decoding JSON#2": {decls: "var (stringMemory, body []byte; errRequest error)\n" +
		"type Request struct{ Tags []string }\n" +
		"func (*Request) ReadJSON(*json.Reader) {}"},
	"## Formatting#1":                                   {decls: "var (b []byte; slug string; n int; err error)"},
	"### Borrowing per item#1":                          {decls: "var (lines []string; w io.Writer)"},
	"### Passing `ctx.Done()` to `Wait` or `Reserve`#1": {decls: "var ctx context.Context"},
	"### Exempting a line to quiet the check#1": {decls: "type page struct{}\n" +
		"func (*page) format(io.Writer) {}"},
	"### Functions written in assembly#2": {decls: "func sum([]int) int { return 0 }"},
	"### What noalloc trusts#1": {decls: "var fmtx fmtxPackage\n" +
		"type fmtxPackage struct{}\n" +
		"func (fmtxPackage) Format(b []byte, n int) []byte { return b }"},
	"### Interface calls#1": {decls: "type Shape interface{ Area() int }\n" +
		"type Square struct{ n int }\n" +
		"func (s Square) Area() int { return s.n * s.n }"},
	"### Error and panic paths#2": {decls: "var (items []string; total int)\n" +
		"func parse(s string) (int, error) { return 0, nil }"},
	"### Error and panic paths#3": {ret: "int", decls: "var (n, limit int; r failer)\n" +
		"type failer struct{}\n" +
		"func (failer) fail(error) {}"},
	"### Error and panic paths#5": {ret: "none", decls: "var (err error; id string; w http.ResponseWriter)"},
	"### Error and panic paths#6": {ret: "(int, error)", decls: "var (err error; items []string)\n" +
		"func logEach([]string) {}"},
	"### First-use setup#1": {decls: "var p struct{ index map[string]int }"},
}

// readmeShared names the sections whose Go blocks share the declarations of
// the section's first block, which the README introduces as shared.
var readmeShared = []string{"## Common mistakes"}

// readmeImports are the packages a README block may use, by the name it uses.
// The Formatting section's fmt is noalloc's own.
var readmeImports = map[string]string{
	"bounded": "github.com/theconsensuslabs/noalloc/bounded", "json": "github.com/theconsensuslabs/noalloc/encoding/json",
	"alloctest": "github.com/theconsensuslabs/noalloc/alloctest", "context": "context", "errors": "errors",
	"fmt": "fmt", "io": "io", "log": "log", "http": "net/http", "os": "os", "strconv": "strconv",
	"strings": "strings", "testing": "testing",
}

const noallocFmt = "github.com/theconsensuslabs/noalloc/fmt"

// readmeBlock is one Go block of the README, with the heading it sits under,
// its section, and its key in readmeStubs.
type readmeBlock struct {
	key, section, code string
	line               int
}

// readmeBlocks is every Go block in the README, in order.
func readmeBlocks(readme string) []readmeBlock {
	var out []readmeBlock
	heading, section := "", ""
	counts := map[string]int{}
	lines := strings.Split(readme, "\n")
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		if strings.HasPrefix(line, "#") && strings.Contains(line, " ") {
			heading = line
			if strings.HasPrefix(line, "## ") || strings.HasPrefix(line, "# ") {
				section = line
			}
			continue
		}
		if line != "```go" {
			continue
		}
		start := i + 1
		for i++; i < len(lines) && lines[i] != "```"; i++ {
		}
		counts[heading]++
		out = append(out, readmeBlock{key: fmt.Sprintf("%s#%d", heading, counts[heading]), section: section,
			code: strings.Join(lines[start:i], "\n"), line: start})
	}
	return out
}

// Every Go block in the README compiles against the packages as they are, so
// a block cannot fall out of step with the API it shows. A block of
// statements is checked as the body of a function; a block of declarations
// as a file. What a block leaves undeclared comes from readmeStubs, or from
// its section's shared declarations. Unused variables and imports are
// allowed, since a block shows part of a use.
func TestEveryReadmeGoBlockCompiles(t *testing.T) {
	readme, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	blocks := readmeBlocks(string(readme))
	if len(blocks) < 30 {
		t.Fatalf("control: found %d Go blocks in the README, want every one", len(blocks))
	}
	paths := []string{noallocFmt}
	for _, p := range readmeImports {
		paths = append(paths, p)
	}
	pkgs, err := packages.Load(&packages.Config{Mode: packages.NeedName | packages.NeedTypes}, paths...)
	if err != nil {
		t.Fatal(err)
	}
	byPath := map[string]*types.Package{}
	for _, p := range pkgs {
		if len(p.Errors) > 0 {
			t.Fatalf("loading %s: %v", p.PkgPath, p.Errors)
		}
		byPath[p.PkgPath] = p.Types
	}
	shared := map[string]string{}
	used := map[string]bool{}
	for _, b := range blocks {
		if slices.Contains(readmeShared, b.section) {
			if _, ok := shared[b.section]; !ok {
				shared[b.section] = b.code
				continue
			}
		}
		stub, ok := readmeStubs[b.key]
		used[b.key] = ok
		decls := stub.decls + "\n" + shared[b.section]
		for _, e := range checkReadmeBlock(b, decls, stub.ret, byPath) {
			t.Errorf("README.md:%d (%s) does not compile: %s\n%s", b.line, b.key, e, b.code)
		}
	}
	for key := range readmeStubs {
		if !used[key] {
			t.Errorf("readmeStubs has %q, which names no README Go block", key)
		}
	}
}

// checkReadmeBlock type-checks b beside decls, and returns the errors other
// than unused names.
func checkReadmeBlock(b readmeBlock, decls, ret string, byPath map[string]*types.Package) []string {
	fmtPath := "fmt"
	if b.section == "## Formatting" {
		fmtPath = noallocFmt
	}
	var imports strings.Builder
	for name, path := range readmeImports {
		if name == "fmt" {
			path = fmtPath
		}
		fmt.Fprintf(&imports, "import %s %q\n", name, path)
	}
	head := "package readme\n" + imports.String()
	src := head + b.code + "\n" + decls + "\n"
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "block.go", src, parser.SkipObjectResolution)
	if err != nil {
		result := "return nil"
		switch ret {
		case "int":
			result = "return 0"
		case "(int, error)":
			result = "return 0, nil"
		case "none":
			ret, result = "", ""
		case "":
			ret = "error"
		}
		src = head + "func _() " + ret + " {\n" + b.code + "\n" + result + "\n}\n" + decls + "\n"
		if f, err = parser.ParseFile(fset, "block.go", src, parser.SkipObjectResolution); err != nil {
			return []string{err.Error()}
		}
	}
	var errs []string
	conf := types.Config{
		Importer: importerFunc(func(path string) (*types.Package, error) {
			if p, ok := byPath[path]; ok {
				return p, nil
			}
			return nil, fmt.Errorf("the README test does not load %s", path)
		}),
		Error: func(err error) {
			msg := err.Error()
			if !strings.Contains(msg, "declared and not used") && !strings.Contains(msg, "imported and not used") {
				errs = append(errs, msg)
			}
		},
	}
	conf.Check("readme", fset, []*ast.File{f}, nil)
	return errs
}

type importerFunc func(path string) (*types.Package, error)

func (f importerFunc) Import(path string) (*types.Package, error) { return f(path) }
