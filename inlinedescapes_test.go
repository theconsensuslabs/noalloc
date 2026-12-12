package noalloc

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestEscapesOfInlinedCallsAreReported checks each way an allocation reaches
// a root through code the compiler inlines into it, for a root of each kind:
// a function, a method of an exported type, and a method of an unexported
// type. The compiler reports such an escape at the outermost call it
// inlined, and when a closure is inlined into an inlined call, it never
// compiles the closure on its own, so it reports nothing inside it.
func TestEscapesOfInlinedCallsAreReported(t *testing.T) {
	dir, err := filepath.Abs("testdata/inlroots")
	if err != nil {
		t.Fatal(err)
	}
	res, err := Check(Config{Dir: dir, Patterns: []string{"."}, Module: "example.com/inlroots", Root: dir,
		SummaryCache: summaryCacheDir})
	if err != nil {
		t.Fatal(err)
	}
	// Each form's findings are exactly those it wants, each a reason's start.
	forms := []struct {
		name, method string
		want         []string
	}{
		{"an inlined allocator", "Reserve", []string{"calls example.com/inldep.Reserve"}},
		{"an inlined composite literal", "New", []string{"calls example.com/inldep.NewLimiter"}},
		{"an inlined allocator in a closure inlined into a generic method", "ReserveInCompute", []string{"calls example.com/inldep.Reserve"}},
		{"a composite literal in a closure inlined into a generic method", "EntryInCompute",
			[]string{"calls example.com/inldep.NewLimiter", "escapes: &entry{...} escapes to heap in the inlined "}},
		{"a composite literal", "Entry", []string{"escapes: &entry{} escapes to heap"}},
		{"an escape beside an inlined call that keeps its local", "EntryOfLocalInCompute",
			[]string{"escapes: &entry{...} escapes to heap in the inlined "}},
		{"an inlined call that keeps its local, in a closure", "LocalInCompute", nil},
		{"a closure that allocates nothing", "CleanCompute", nil},
		{"a call of a func value", "Dyn", nil},
		{"a generic allocator in a closure inlined into a generic method", "BoxInCompute", []string{"calls example.com/inldep.Box"}},
		{"a generic allocator whose result stays local, in a closure", "BoxKeptInCompute", nil},
		{"an escape beside a generic call that keeps its local", "EntryOfBoxInCompute",
			[]string{"escapes: &entry{...} escapes to heap in the inlined "}},
		{"a composite literal beside a call, not inlined, whose callee writes the same", "LiteralBesideCallInCompute",
			[]string{"calls example.com/inldep.Keep", "escapes: map[string]any{...} escapes to heap in the inlined ", "escapes: n escapes to heap in the inlined ", "map write"}},
		{"a callee whose inlined helper's allocation stays local", "DirectClean", nil},
		{"a callee whose inlined helper's allocation escapes", "DirectEscapes", []string{"calls example.com/inldep.Wrap"}},
	}
	roots := []struct{ kind, prefix string }{
		{"function", "example.com/inlroots.Func"},
		{"method of an exported type", "(example.com/inlroots.Exported).Method"},
		{"method of an unexported type", "(*example.com/inlroots.unexported).Method"},
	}
	for _, r := range roots {
		for _, f := range forms {
			t.Run(r.kind+"/"+f.name, func(t *testing.T) {
				root := r.prefix + f.method
				var got []string
				for _, fd := range res.Findings {
					if fd.Func == root || strings.HasPrefix(fd.Func, root+"$") {
						got = append(got, fd.Reasons...)
					}
				}
				matches := func(reason, want string) bool { return strings.HasPrefix(reason, want) }
				for _, w := range f.want {
					if !slices.ContainsFunc(got, func(reason string) bool { return matches(reason, w) }) {
						t.Errorf("%s: no finding %q; findings %q", root, w, got)
					}
				}
				for _, reason := range got {
					if !slices.ContainsFunc(f.want, func(w string) bool { return matches(reason, w) }) {
						t.Errorf("%s: unwanted finding %q", root, reason)
					}
				}
			})
		}
	}
	for _, c := range res.CrossCheck.Calls {
		t.Errorf("the compiled code allocates where noalloc found nothing: %+v", c)
	}
	for _, u := range res.CrossCheck.Unmatched {
		t.Errorf("compiled, but noalloc has no function by that name: %s", u)
	}
}

// TestTheCrossCheckFlagsAMissedCallBesideAnother drops one of two calls'
// findings on a line before the cross-check compares them with the compiled
// code. The compiled code of the dropped callee, a generic function inlined
// into the line, allocates there, and another call's finding on the same line
// must not explain it.
func TestTheCrossCheckFlagsAMissedCallBesideAnother(t *testing.T) {
	dir, err := filepath.Abs("testdata/inlroots")
	if err != nil {
		t.Fatal(err)
	}
	line := 0
	testHookFound = func(found map[string]map[int]*Finding) {
		for l, f := range found["inlroots.go"] {
			if strings.HasPrefix(f.Func, "example.com/inlroots.FuncReserveAndBoxInCompute") {
				line = l
				f.Reasons = slices.DeleteFunc(f.Reasons, func(r string) bool { return strings.Contains(r, "inldep.Box") })
			}
		}
	}
	t.Cleanup(func() { testHookFound = nil })
	res, err := Check(Config{Dir: dir, Patterns: []string{"."}, Module: "example.com/inlroots", Root: dir,
		SummaryCache: summaryCacheDir})
	if err != nil {
		t.Fatal(err)
	}
	if line == 0 {
		t.Fatal("no finding for FuncReserveAndBoxInCompute's closure")
	}
	for _, c := range res.CrossCheck.Calls {
		if c.File == "inlroots.go" && c.Line == line && c.Runtime == "newobject" {
			return
		}
	}
	t.Errorf("the cross-check did not flag the allocation of the dropped call at inlroots.go:%d; calls %+v", line, res.CrossCheck.Calls)
}
