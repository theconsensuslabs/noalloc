package alloctest

import (
	"fmt"
	"go/ast"
	"go/build"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"slices"
	"strings"
	"testing"
)

// The copies of runtime internals build only on the toolchain they were
// checked on. Every other toolchain gets the package with one compile error,
// naming what to check, rather than copies that may no longer match.
func TestRuntimeCopiesBuildOnlyOnTheToolchainTheyWereCheckedOn(t *testing.T) {
	for _, c := range []struct {
		minor   int
		checked bool
	}{{26, false}, {27, true}, {28, false}} {
		t.Run(fmt.Sprintf("go1.%d", c.minor), func(t *testing.T) {
			ctx := build.Default
			ctx.ReleaseTags = nil
			for i := 1; i <= c.minor; i++ {
				ctx.ReleaseTags = append(ctx.ReleaseTags, fmt.Sprintf("go1.%d", i))
			}
			pkg, err := ctx.ImportDir(".", 0)
			if err != nil {
				t.Fatal(err)
			}
			has := func(name string) bool { return slices.Contains(pkg.GoFiles, name) }
			if has("runtime_go127.go") != c.checked || has("runtime_unverified.go") == c.checked {
				t.Fatalf("builds %v", pkg.GoFiles)
			}
			if c.checked {
				return
			}
			fset := token.NewFileSet()
			var files []*ast.File
			for _, name := range pkg.GoFiles {
				f, err := parser.ParseFile(fset, name, nil, parser.ParseComments)
				if err != nil {
					t.Fatal(err)
				}
				files = append(files, f)
			}
			var errs []string
			conf := types.Config{Importer: importer.Default(), Error: func(err error) { errs = append(errs, err.Error()) }}
			conf.Check("alloctest", fset, files, nil)
			if len(errs) != 1 || !strings.Contains(errs[0], "checked only on go1.27") {
				t.Errorf("the package fails with %d error(s), want the one naming what to check:\n%s", len(errs), strings.Join(errs, "\n"))
			}
		})
	}
}
