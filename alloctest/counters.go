package alloctest

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// counterFields are the runtime.MemStats fields that count every allocation in
// the process.
var counterFields = []string{"TotalAlloc", "Mallocs"}

// counterMetrics are the runtime/metrics names that count every allocation or
// free in the process, as bytes or objects.
var counterMetrics = []string{"/gc/heap/allocs", "/gc/heap/tiny/allocs", "/gc/heap/frees"}

// CounterReads lists each place under root, a module's directory, that reads a
// process-wide allocation counter: runtime.MemStats's TotalAlloc or Mallocs, the
// runtime/metrics allocation counters, or testing.AllocsPerRun. Those count
// every goroutine's allocations and the runtime's own, so a test that reads
// them can fail under load; Measure counts only the code measured. A function
// or method in the module that reads one, directly or through another, is a
// reader, and naming a function that reads, to call it or to pass it on, or
// calling a method that reads, is a read too, so a helper cannot hide its
// callers. A method call is matched by the method's name alone, so a call of
// another type's method with a reader's name is listed too. A TotalAlloc or
// Mallocs field counts only in a package that names runtime.MemStats.
//
// allowed maps a file's path, relative to root with forward slashes, to why it
// may read them. An entry for a file that no longer reads them, or with no
// reason, is listed too, so the table only shrinks. Directories named testdata,
// vendor, or starting with a dot, and nested modules, are skipped.
func CounterReads(root string, allowed map[string]string) ([]string, error) {
	module := ""
	if mod, err := os.ReadFile(filepath.Join(root, "go.mod")); err == nil {
		for line := range strings.SplitSeq(string(mod), "\n") {
			if rest, ok := strings.CutPrefix(strings.TrimSpace(line), "module "); ok {
				module = strings.Trim(strings.TrimSpace(rest), `"`)
				break
			}
		}
	}
	var files []*counterFile
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			name := d.Name()
			if path != root && (name == "testdata" || name == "vendor" || strings.HasPrefix(name, ".") || hasGoMod(path)) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		files = append(files, newCounterFile(filepath.ToSlash(rel), f, module))
		return nil
	})
	if err != nil {
		return nil, err
	}
	memStats := map[string]bool{}
	for _, f := range files {
		if namesMemStats(f.ast) {
			memStats[f.dir] = true
		}
	}
	// readers are the module's functions and methods that read a counter,
	// found again until none is added, so a helper's helper counts.
	readers := map[string]string{}
	for grew := true; grew; {
		grew = false
		for _, f := range files {
			for _, d := range f.ast.Decls {
				fn, ok := d.(*ast.FuncDecl)
				if !ok || fn.Body == nil {
					continue
				}
				key := readerKey(f.dir, fn.Name.Name, fn.Recv != nil)
				if readers[key] != "" {
					continue
				}
				if reads := f.reads(fset, fn.Body, readers, memStats[f.dir]); len(reads) > 0 {
					readers[key] = reads[0]
					grew = true
				}
			}
		}
	}
	var out []string
	reading := map[string]bool{}
	for _, f := range files {
		reads := f.reads(fset, f.ast, readers, memStats[f.dir])
		if len(reads) == 0 {
			continue
		}
		reading[f.rel] = true
		if _, ok := allowed[f.rel]; ok {
			continue
		}
		for _, r := range reads {
			out = append(out, fmt.Sprintf("%s:%s; measure with alloctest instead", f.rel, r))
		}
	}
	for rel, why := range allowed {
		switch {
		case strings.TrimSpace(why) == "":
			out = append(out, fmt.Sprintf("%s: allowed with no reason", rel))
		case !reading[rel]:
			out = append(out, fmt.Sprintf("%s: allowed, but reads no process-wide allocation counter; remove it from the table", rel))
		}
	}
	slices.Sort(out)
	return out, nil
}

// counterFile is one parsed file and what its names refer to.
type counterFile struct {
	rel, dir string
	ast      *ast.File
	// testing is what the file calls the testing package: "" when it does
	// not import it, "." when it imports it into its own scope.
	testing string
	// packages maps each name the file imports a package of the module under
	// to that package's directory, relative to the module's root.
	packages map[string]string
}

func newCounterFile(rel string, f *ast.File, module string) *counterFile {
	c := &counterFile{rel: rel, dir: path.Dir(rel), ast: f, testing: testingName(f), packages: map[string]string{}}
	for _, imp := range f.Imports {
		p, _ := strconv.Unquote(imp.Path.Value)
		dir, ok := strings.CutPrefix(p, module+"/")
		if module == "" || !ok {
			continue
		}
		name := path.Base(p)
		if imp.Name != nil {
			name = imp.Name.Name
		}
		c.packages[name] = dir
	}
	return c
}

// readerKey names a function, or a method by its name alone, in dir.
func readerKey(dir, name string, method bool) string {
	if method {
		return dir + " ." + name
	}
	return dir + " " + name
}

// namesMemStats reports whether f names runtime.MemStats or calls
// runtime.ReadMemStats.
func namesMemStats(f *ast.File) bool {
	found := false
	ast.Inspect(f, func(n ast.Node) bool {
		if s, ok := n.(*ast.SelectorExpr); ok && (s.Sel.Name == "MemStats" || s.Sel.Name == "ReadMemStats") {
			found = true
		}
		return !found
	})
	return found
}

func testingName(f *ast.File) string {
	for _, imp := range f.Imports {
		if p, _ := strconv.Unquote(imp.Path.Value); p == "testing" {
			if imp.Name != nil {
				return imp.Name.Name
			}
			return "testing"
		}
	}
	return ""
}

func hasGoMod(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, "go.mod"))
	return err == nil
}

// reads is each read in n, a node of f, as "line: what": a counter read, or a
// use of one of readers, each with what it reads. memStats is whether f's
// package names runtime.MemStats, without which a TotalAlloc or Mallocs field
// is some other type's.
func (f *counterFile) reads(fset *token.FileSet, n ast.Node, readers map[string]string, memStats bool) []string {
	var out []string
	at := func(n ast.Node, what string) {
		out = append(out, fmt.Sprintf("%d: %s", fset.Position(n.Pos()).Line, what))
	}
	uses := func(n ast.Node, name, key string) {
		if why := readers[key]; why != "" {
			_, what, _ := strings.Cut(why, ": ")
			at(n, "calls "+name+", which "+what)
		}
	}
	ast.Inspect(n, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncDecl:
			// A declaration's own name is not a use of it.
			if n.Body != nil {
				ast.Inspect(n.Body, func(m ast.Node) bool {
					return f.read(m, at, uses, memStats)
				})
			}
			return false
		}
		return f.read(n, at, uses, memStats)
	})
	return out
}

// read reports what n reads, if anything, and whether to look inside it.
func (f *counterFile) read(n ast.Node, at func(ast.Node, string), uses func(ast.Node, string, string), memStats bool) bool {
	switch n := n.(type) {
	case *ast.SelectorExpr:
		if memStats && slices.Contains(counterFields, n.Sel.Name) {
			at(n, "reads "+n.Sel.Name)
		}
		x, ok := n.X.(*ast.Ident)
		switch {
		case ok && f.testing != "" && x.Name == f.testing && n.Sel.Name == "AllocsPerRun":
			at(n, "calls testing.AllocsPerRun")
		case ok && f.packages[x.Name] != "":
			uses(n, x.Name+"."+n.Sel.Name, readerKey(f.packages[x.Name], n.Sel.Name, false))
			return false
		}
		// The selected name is a field or method, not a function of the
		// package, so only what it selects from is looked at.
		ast.Inspect(n.X, func(m ast.Node) bool { return f.read(m, at, uses, memStats) })
		return false
	case *ast.CallExpr:
		// A call of a selected name that is not a package's is a method call.
		if s, ok := n.Fun.(*ast.SelectorExpr); ok {
			if x, ok := s.X.(*ast.Ident); !ok || f.packages[x.Name] == "" {
				uses(s, s.Sel.Name, readerKey(f.dir, s.Sel.Name, true))
			}
		}
	case *ast.Ident:
		if f.testing == "." && n.Name == "AllocsPerRun" {
			at(n, "calls testing.AllocsPerRun")
		}
		uses(n, n.Name, readerKey(f.dir, n.Name, false))
	case *ast.BasicLit:
		if n.Kind == token.STRING {
			for _, m := range counterMetrics {
				if strings.Contains(n.Value, m+":") {
					at(n, "reads "+m)
				}
			}
		}
	}
	return true
}

// NoCounterReads fails t for each place under root, a module's directory, that
// reads a process-wide allocation counter and is not in one of the allowed
// tables, as CounterReads finds them. A module keeps its tables beside the test
// that calls it, typically one of the files that may read a counter for good
// and one of the tests still to convert, which only shrinks. It reads every Go
// file in the module, so the test calling it should not run in parallel with
// tests that write Go files.
func NoCounterReads(t testing.TB, root string, allowed ...map[string]string) {
	t.Helper()
	all := map[string]string{}
	for _, table := range allowed {
		for file, why := range table {
			if _, dup := all[file]; dup {
				t.Errorf("alloctest: %s is in more than one allowed table", file)
			}
			all[file] = why
		}
	}
	reads, err := CounterReads(root, all)
	if err != nil {
		t.Fatal(err)
	}
	if len(reads) > 0 {
		t.Errorf("process-wide allocation counters read outside alloctest; measure through alloctest instead:\n%s", strings.Join(reads, "\n"))
	}
}
