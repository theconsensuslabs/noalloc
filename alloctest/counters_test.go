package alloctest

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func writeModule(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, src := range files {
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// Every way of reading a process-wide allocation counter is found, in test files
// and in helpers that are not, and nothing else is.
func TestCounterReadsFindsEveryKind(t *testing.T) {
	root := writeModule(t, map[string]string{
		"go.mod": "module m\n",
		"a_test.go": `package m
import ("runtime"; "testing")
func f(t *testing.T) { var ms runtime.MemStats; runtime.ReadMemStats(&ms); _ = ms.TotalAlloc }`,
		"b_test.go": `package m
import "runtime"
func g() uint64 { var ms runtime.MemStats; runtime.ReadMemStats(&ms); return ms.Mallocs }`,
		"c_test.go": `package m
import "runtime/metrics"
var s = []metrics.Sample{{Name: "/gc/heap/allocs:bytes"}}`,
		"d_test.go": `package m
import tt "testing"
var _ = tt.AllocsPerRun`,
		"internal/w/w.go": `package w
import "testing"
func h(f func()) float64 { return testing.AllocsPerRun(1, f) }`,
		"clean_test.go": `package m
import "runtime"
func k() uint64 { var ms runtime.MemStats; runtime.ReadMemStats(&ms); return ms.HeapInuse }`,
		"testdata/x_test.go":  "package x\nvar _ = ms.TotalAlloc\n",
		"nested/go.mod":       "module n\n",
		"nested/n_test.go":    "package n\nvar _ = ms.Mallocs\n",
		".hidden/h_test.go":   "package h\nvar _ = ms.Mallocs\n",
		"notes/readme.txt.go": "package notes\n",
	})
	got, err := CounterReads(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"a_test.go:3: reads TotalAlloc; measure with alloctest instead",
		"b_test.go:3: reads Mallocs; measure with alloctest instead",
		"c_test.go:3: reads /gc/heap/allocs; measure with alloctest instead",
		"d_test.go:3: calls testing.AllocsPerRun; measure with alloctest instead",
		"internal/w/w.go:3: calls testing.AllocsPerRun; measure with alloctest instead",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// Every way to reach a counter is found, through a function, a method, a
// function value, a dot import, any allocation metric, or a helper in another
// package, and no look-alike is: another type's field of the same name, a
// method named AllocsPerRun, a metric named in prose, or a name in another
// package that matches a reader's.
func TestCounterReadsFindsEveryWayToReachACounter(t *testing.T) {
	root := writeModule(t, map[string]string{
		"go.mod": "module m\n",
		"helpers_test.go": `package m
import "runtime"
type meter struct{ ms runtime.MemStats }
func (m *meter) cost() uint64 { runtime.ReadMemStats(&m.ms); return m.ms.Mallocs }
func least() uint64 { var m meter; return m.cost() }`,
		"method_test.go": "package m\nfunc a(m *meter) { _ = m.cost() }\n",
		"value_test.go":  "package m\nfunc run(f func() uint64) {}\nfunc b() { run(least) }\n",
		"dot_test.go": `package m
import . "testing"
var _ = AllocsPerRun`,
		"tiny_test.go": "package m\nvar _ = \"/gc/heap/tiny/allocs:objects\"\n",
		"internal/h/h.go": `package h
import "runtime"
func Least() uint64 { var ms runtime.MemStats; runtime.ReadMemStats(&ms); return ms.TotalAlloc }`,
		"cross_test.go": `package m
import "m/internal/h"
func c() { _ = h.Least() }`,
		"lookalike/l_test.go": `package lookalike
type stats struct{ Mallocs, TotalAlloc uint64 }
type bench struct{}
func (bench) AllocsPerRun() {}
func d(s stats, b bench) { _ = s.Mallocs + s.TotalAlloc; b.AllocsPerRun() }
type row struct{ cost uint64 }
func g(r row) uint64 { return r.cost }
const doc = "see /gc/heap/allocs in the runtime/metrics docs"
func least() uint64 { return 0 }
func e() { _ = least() }`,
	})
	got, err := CounterReads(root, map[string]string{"helpers_test.go": "the helpers", "internal/h/h.go": "the helper"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"cross_test.go:3: calls h.Least, which reads TotalAlloc; measure with alloctest instead",
		"dot_test.go:3: calls testing.AllocsPerRun; measure with alloctest instead",
		"method_test.go:2: calls cost, which reads Mallocs; measure with alloctest instead",
		"tiny_test.go:2: reads /gc/heap/tiny/allocs; measure with alloctest instead",
		"value_test.go:3: calls least, which calls cost, which reads Mallocs; measure with alloctest instead",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// An allowed file is not listed; an allowance with no reason, or for a file that
// reads no counter, is.
func TestCounterReadsHoldsTheTableToItsFiles(t *testing.T) {
	root := writeModule(t, map[string]string{
		"go.mod":     "module m\n",
		"a_test.go":  "package m\nvar _ = ms.TotalAlloc\n",
		"b_test.go":  "package m\nvar _ = ms.Mallocs\n",
		"c_test.go":  "package m\nvar _ = ms.HeapInuse\n",
		"ms_test.go": "package m\nimport \"runtime\"\nvar ms runtime.MemStats\n",
	})
	got, err := CounterReads(root, map[string]string{
		"a_test.go": "measures the runtime itself",
		"b_test.go": " ",
		"c_test.go": "converted long ago",
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"b_test.go: allowed with no reason",
		"c_test.go: allowed, but reads no process-wide allocation counter; remove it from the table",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// A file that calls a function reading a counter reads one too, however many
// helpers stand between them, so allowing the helper's file does not hide a
// test that calls it. Only calls in the helper's own directory count.
func TestCounterReadsFindsCallersOfAnAllowedHelper(t *testing.T) {
	root := writeModule(t, map[string]string{
		"go.mod": "module m\n",
		"helpers_test.go": `package m
import "runtime"
func least() uint64 { var ms runtime.MemStats; runtime.ReadMemStats(&ms); return ms.Mallocs }
func perRequest() uint64 { return least() }`,
		"a_test.go":       "package m\nfunc a() { _ = least() }\n",
		"b_test.go":       "package m\nfunc b() { _ = perRequest() }\n",
		"c_test.go":       "package m\nfunc c() { _ = notAReader() }\nfunc notAReader() int { return 0 }\n",
		"other/o_test.go": "package other\nfunc o() { _ = least() }\n",
	})
	got, err := CounterReads(root, map[string]string{"helpers_test.go": "the helpers every allocation test uses"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"a_test.go:2: calls least, which reads Mallocs; measure with alloctest instead",
		"b_test.go:2: calls perRequest, which calls least, which reads Mallocs; measure with alloctest instead",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// recorder is a testing.TB that keeps what a check reports instead of failing.
type recorder struct {
	testing.TB
	errors []string
}

func (r *recorder) Helper() {}
func (r *recorder) Errorf(format string, args ...any) {
	r.errors = append(r.errors, fmt.Sprintf(format, args...))
}

// NoCounterReads reports a read no table allows, accepts one any table allows,
// and refuses a file two tables both list.
func TestNoCounterReadsChecksAgainstEveryTable(t *testing.T) {
	root := writeModule(t, map[string]string{
		"go.mod":     "module m\n",
		"a_test.go":  "package m\nvar _ = ms.TotalAlloc\n",
		"b_test.go":  "package m\nvar _ = ms.Mallocs\n",
		"ms_test.go": "package m\nimport \"runtime\"\nvar ms runtime.MemStats\n",
	})
	for _, tc := range []struct {
		name   string
		tables []map[string]string
		want   []string
	}{
		{"neither allowed", nil, []string{"a_test.go", "b_test.go"}},
		{"one table each", []map[string]string{{"a_test.go": "reads the runtime"}, {"b_test.go": "to convert"}}, nil},
		{"one left out", []map[string]string{{"a_test.go": "reads the runtime"}}, []string{"b_test.go"}},
		{"listed twice", []map[string]string{{"a_test.go": "x", "b_test.go": "y"}, {"a_test.go": "z"}}, []string{"more than one allowed table"}},
	} {
		r := &recorder{TB: t}
		NoCounterReads(r, root, tc.tables...)
		got := strings.Join(r.errors, "\n")
		if (len(tc.want) == 0) != (got == "") {
			t.Errorf("%s: reported %q", tc.name, got)
		}
		for _, w := range tc.want {
			if !strings.Contains(got, w) {
				t.Errorf("%s: report %q does not name %s", tc.name, got, w)
			}
		}
	}
}
