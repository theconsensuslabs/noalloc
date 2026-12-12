package noalloc

import (
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestLostCompilerOutputIsCompiledAgain removes a package's saved compiler
// output from a build cache that still holds the package's compile, as a
// cache cleared while a build was running can leave it. go then prints no
// escape report for the package, and Check has to compile it again rather
// than judge the package from the empty report: it finds what it finds with
// the cache whole. It does so for a dependency, which only the build of what
// calls out of the module reports on, and for the module's own package, which
// Check's build of the module reports on as well.
func TestLostCompilerOutputIsCompiledAgain(t *testing.T) {
	dir, err := filepath.Abs("testdata/inlroots")
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		pkg string
		// of reports whether saved compiler output is the package's.
		of func(out []byte) bool
	}{
		{"example.com/inldep", func(out []byte) bool {
			return bytes.Contains(out, []byte("inldep.go:")) && bytes.Contains(out, []byte("can inline")) && !bytes.Contains(out, []byte("inlroots.go"))
		}},
		{"example.com/inlroots", func(out []byte) bool {
			return bytes.Contains(out, []byte("inlroots.go:")) && bytes.Contains(out, []byte("can inline"))
		}},
	}
	for _, tc := range cases {
		t.Run(tc.pkg, func(t *testing.T) {
			gocache := t.TempDir()
			env := append(os.Environ(), "GOCACHE="+gocache)
			check := func() ([]string, error) {
				res, err := Check(Config{Dir: dir, Patterns: []string{"."}, Module: "example.com/inlroots", Root: dir,
					Env: env, SummaryCache: t.TempDir()})
				if err != nil {
					return nil, err
				}
				var found []string
				for _, f := range res.Findings {
					found = append(found, fmt.Sprintf("%s:%d %s %q", f.File, f.Line, f.Func, f.Reasons))
				}
				slices.Sort(found)
				return found, nil
			}
			whole, err := check()
			if err != nil {
				t.Fatal(err)
			}
			removed := 0
			filepath.WalkDir(gocache, func(path string, d fs.DirEntry, err error) error {
				if err != nil || d.IsDir() || !strings.HasSuffix(path, "-d") {
					return err
				}
				if b, err := os.ReadFile(path); err == nil && tc.of(b) {
					removed++
					return os.Remove(path)
				}
				return nil
			})
			if removed == 0 {
				t.Fatalf("the cache holds no compiler output of %s", tc.pkg)
			}
			healed, err := check()
			if err != nil {
				t.Fatalf("Check with the compiler output of %s lost: %v", tc.pkg, err)
			}
			if !slices.Equal(healed, whole) {
				t.Errorf("with the compiler output of %s lost, Check found\n%s\nand with the cache whole\n%s",
					tc.pkg, strings.Join(healed, "\n"), strings.Join(whole, "\n"))
			}
		})
	}
}
