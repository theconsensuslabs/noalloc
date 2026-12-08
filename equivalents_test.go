package noalloc

import (
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"go/types"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	nofmt "github.com/theconsensuslabs/noalloc/fmt"
	nourl "github.com/theconsensuslabs/noalloc/net/url"
	"golang.org/x/tools/go/packages"
)

// equivalentCalls calls each function the Equivalents list names, one root
// each, in the list's order.
var equivalentCalls = map[string]string{
	"strconv.Itoa":                               "return strconv.Itoa(n)",
	"strconv.FormatInt":                          "return strconv.FormatInt(int64(n), 10)",
	"strconv.FormatUint":                         "return strconv.FormatUint(uint64(n), 10)",
	"strconv.FormatFloat":                        "return strconv.FormatFloat(float64(n), 'g', -1, 64)",
	"strconv.Quote":                              "return strconv.Quote(s)",
	"encoding/hex.EncodeToString":                "return hex.EncodeToString(b)",
	"(*encoding/base64.Encoding).EncodeToString": "return base64.StdEncoding.EncodeToString(b)",
	"net/url.QueryEscape":                        "return url.QueryEscape(s)",
	"fmt.Sprintf":                                "return fmt.Sprintf(\"%d\", n)",
	"fmt.Sprint":                                 "return fmt.Sprint(n)",
	"fmt.Sprintln":                               "return fmt.Sprintln(n)",
	"fmt.Appendf":                                "return string(fmt.Appendf(b, \"%d\", n))",
	"fmt.Append":                                 "return string(fmt.Append(b, n))",
	"fmt.Appendln":                               "return string(fmt.Appendln(b, n))",
	"fmt.Fprintf":                                "fmt.Fprintf(w, \"%d\", n); return \"\"",
	"fmt.Fprint":                                 "fmt.Fprint(w, n); return \"\"",
	"fmt.Fprintln":                               "fmt.Fprintln(w, n); return \"\"",
}

// TestEachEquivalentIsWhatCheckReports checks the Equivalents list against
// Check: a root that calls each function the list names is reported as
// "calls" that function by exactly the name the list gives, so a misspelled
// or stale name, which would match no line, fails here.
func TestEachEquivalentIsWhatCheckReports(t *testing.T) {
	uses, err := ParseEquivalents(strings.Split(Equivalents, "\n"))
	if err != nil {
		t.Fatal(err)
	}
	var src strings.Builder
	var names []string
	for fn := range uses {
		names = append(names, fn)
	}
	slices.Sort(names)
	for i, fn := range names {
		call, ok := equivalentCalls[fn]
		if !ok {
			t.Errorf("equivalents.txt lists %s, which equivalentCalls has no call for", fn)
			continue
		}
		fmt.Fprintf(&src, "\n//noalloc:root\nfunc Equivalent%d(s string, n int, b []byte, t time.Time, w http.ResponseWriter) string {\n\t%s\n}\n", i, call)
	}
	for fn := range equivalentCalls {
		if _, ok := uses[fn]; !ok {
			t.Errorf("equivalentCalls has a call for %s, which equivalents.txt does not list", fn)
		}
	}
	res := checkWith(t, []string{"encoding/hex", "net/http", "net/url", "time"}, src.String())
	for i, fn := range names {
		root := fmt.Sprintf("fixture.Equivalent%d", i)
		found := slices.ContainsFunc(res.Findings, func(f Finding) bool {
			return f.Func == root && slices.Contains(f.Reasons, "calls "+fn)
		})
		if !found {
			var got []string
			for _, f := range res.Findings {
				if f.Func == root {
					got = append(got, f.Reasons...)
				}
			}
			t.Errorf("a call to %s is reported as %q, not \"calls %s\"", fn, got, fn)
		}
	}
}

// TestEachEquivalentNamesAFunction checks that each replacement in the
// Equivalents list is a function or method that exists, as SSA names it.
func TestEachEquivalentNamesAFunction(t *testing.T) {
	uses, err := ParseEquivalents(strings.Split(Equivalents, "\n"))
	if err != nil {
		t.Fatal(err)
	}
	type target struct{ pkg, recv, name string }
	want := map[string]target{}
	var paths []string
	for _, use := range uses {
		var tg target
		s := use
		if strings.HasPrefix(s, "(") {
			recv, rest, _ := strings.Cut(s[1:], ").")
			tg.recv, tg.name = recv, rest
			s = strings.TrimPrefix(recv, "*")
			dot := strings.LastIndex(s, ".")
			tg.pkg = s[:dot]
			tg.recv = strings.TrimPrefix(recv, "*")[dot+1:]
		} else {
			dot := strings.LastIndex(s, ".")
			tg.pkg, tg.name = s[:dot], s[dot+1:]
		}
		want[use] = tg
		if !slices.Contains(paths, tg.pkg) {
			paths = append(paths, tg.pkg)
		}
	}
	dir, err := filepath.Abs(".")
	if err != nil {
		t.Fatal(err)
	}
	pkgs, err := packages.Load(&packages.Config{Mode: packages.NeedTypes | packages.NeedName, Dir: dir}, paths...)
	if err != nil {
		t.Fatal(err)
	}
	byPath := map[string]*types.Package{}
	for _, p := range pkgs {
		if len(p.Errors) > 0 {
			t.Errorf("loading %s: %v", p.PkgPath, p.Errors)
		}
		byPath[p.PkgPath] = p.Types
	}
	for use, tg := range want {
		p := byPath[tg.pkg]
		if p == nil {
			t.Errorf("%s: no package %s", use, tg.pkg)
			continue
		}
		if tg.recv == "" {
			if _, ok := p.Scope().Lookup(tg.name).(*types.Func); !ok {
				t.Errorf("%s: %s has no function %s", use, tg.pkg, tg.name)
			}
			continue
		}
		tn, ok := p.Scope().Lookup(tg.recv).(*types.TypeName)
		if !ok {
			t.Errorf("%s: %s has no type %s", use, tg.pkg, tg.recv)
			continue
		}
		pointer := strings.HasPrefix(use, "(*")
		var recv types.Type = tn.Type()
		if pointer {
			recv = types.NewPointer(recv)
		}
		obj, _, _ := types.LookupFieldOrMethod(recv, true, p, tg.name)
		if _, ok := obj.(*types.Func); !ok {
			t.Errorf("%s: %s has no method %s", use, recv, tg.name)
		}
	}
}

// TestALineWithAnEquivalentMustSwitch checks the ratchet's hold on lines
// that call a function with a replacement: such a line names it as Use,
// found or listed; a reworded statement that still calls it is added rather
// than restated; and RequireEquivalents fails it even when listed, and an
// exemption that covers such a call.
func TestALineWithAnEquivalentMustSwitch(t *testing.T) {
	r := Ratchet{Baselines: []Baseline{{"a", filepath.Join(t.TempDir(), "a.txt")}},
		Equivalents: []string{"strconv.Itoa: strconv.AppendInt # a comment"}}
	writeFile(t, r.Baselines[0].File, "a.go | f | calls strconv.Itoa | s=strconv.Itoa(n)\na.go | f | map write | h.Set(k,v)\n")
	listed := &Result{Findings: []Finding{finding("a", "f", "calls strconv.Itoa", "s=strconv.Itoa(n)"),
		finding("a", "f", "map write", "h.Set(k,v)")}}
	d, err := r.Compare(listed)
	if err != nil {
		t.Fatal(err)
	}
	if !d.Clean() {
		t.Fatalf("a listed line drifted without RequireEquivalents: %+v", d)
	}
	uses := map[string]string{}
	for _, l := range d.Baselines[0].Listed {
		uses[l.Reason] = l.Use
	}
	if uses["calls strconv.Itoa"] != "strconv.AppendInt" || uses["map write"] != "" {
		t.Errorf("listed lines use %q, want strconv.AppendInt for the call and nothing for the map write", uses)
	}

	reworded := &Result{Findings: []Finding{finding("a", "f", "calls strconv.Itoa", "t=strconv.Itoa(n)"),
		finding("a", "f", "map write", "h[k]=v")}}
	if d, err = r.Compare(reworded); err != nil {
		t.Fatal(err)
	}
	b := d.Baselines[0]
	if len(b.Restated) != 1 || b.Restated[0].Old.Reason != "map write" {
		t.Errorf("restated %v, want only the map write", b.Restated)
	}
	if len(b.Added) != 1 || b.Added[0].Use != "strconv.AppendInt" || len(b.Stale) != 1 || b.Stale[0].Source != "s=strconv.Itoa(n)" {
		t.Errorf("added %v and stale %v, want the reworded call added with its replacement and the old one stale", b.Added, b.Stale)
	}

	r.RequireEquivalents = true
	r.uses = nil
	listed.Exemptions = []Exemption{
		{File: "a.go", Func: "g", Reason: "cursor: kept", Covers: []string{"g: calls strconv.Itoa"}},
		{File: "a.go", Func: "h", Reason: "cursor: kept", Covers: []string{"h: calls strconv.Quote", "h: calls strconv.Itoa, which may grow reused memory"}},
	}
	if d, err = r.Compare(listed); err != nil {
		t.Fatal(err)
	}
	if d.Clean() || len(d.Replaceable) != 1 || d.Replaceable[0].Source != "s=strconv.Itoa(n)" ||
		len(d.ReplaceableExemptions) != 1 || d.ReplaceableExemptions[0].Func != "g" {
		t.Errorf("replaceable %v and exemptions %v, want the listed call and g's exemption", d.Replaceable, d.ReplaceableExemptions)
	}
}

// TestAMalformedEquivalentIsAnError checks that an equivalents line must name
// a function and one replacement, and a function only one replacement.
func TestAMalformedEquivalentIsAnError(t *testing.T) {
	for _, lines := range [][]string{{"strconv.Itoa"}, {"strconv.Itoa:"}, {": strconv.AppendInt"}, {"strconv.Itoa: a b"},
		{"a b: c"}, {"f: g", "f: h"}} {
		if _, err := ParseEquivalents(lines); err == nil {
			t.Errorf("ParseEquivalents(%q) = nil error", lines)
		}
	}
	if _, err := ParseEquivalents([]string{"f: g", "f: g"}); err != nil {
		t.Errorf("a line repeated is an error: %v", err)
	}
}

// replacementCalls calls each replacement the Equivalents list names, as the
// body of a //noalloc:append function of dst, s, n, and b.
var replacementCalls = map[string]string{
	"strconv.AppendInt":                        "return strconv.AppendInt(dst, int64(n), 10)",
	"strconv.AppendUint":                       "return strconv.AppendUint(dst, uint64(n), 10)",
	"strconv.AppendFloat":                      "return strconv.AppendFloat(dst, float64(n), 'g', -1, 64)",
	"strconv.AppendQuote":                      "return strconv.AppendQuote(dst, s)",
	"encoding/hex.AppendEncode":                "return hex.AppendEncode(dst, b)",
	"(*encoding/base64.Encoding).AppendEncode": "return base64.StdEncoding.AppendEncode(dst, b)",
	"github.com/theconsensuslabs/noalloc/net/url.AppendQueryEscaped": "return nourl.AppendQueryEscaped(dst, s)",
	"github.com/theconsensuslabs/noalloc/fmt.Appendf":                "return nofmt.Appendf(dst, \"%s %d\", nofmt.S(s), nofmt.I(n))",
	"github.com/theconsensuslabs/noalloc/fmt.Append":                 "return nofmt.Append(dst, nofmt.S(s), nofmt.I(n))",
	"github.com/theconsensuslabs/noalloc/fmt.Appendln":               "return nofmt.Appendln(dst, nofmt.S(s), nofmt.I(n))",
}

// TestEachReplacementAllocatesNothing checks each replacement the
// Equivalents list names with noalloc, from a module that calls it and
// checks noalloc's own packages from source: none may be reported.
func TestEachReplacementAllocatesNothing(t *testing.T) {
	uses, err := ParseEquivalents(strings.Split(Equivalents, "\n"))
	if err != nil {
		t.Fatal(err)
	}
	here, err := filepath.Abs(".")
	if err != nil {
		t.Fatal(err)
	}
	sum, err := os.ReadFile("go.sum")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "go.mod"), "module equiv\n\ngo 1.27.0\n\nrequire github.com/theconsensuslabs/noalloc v0.0.0\n\n"+
		"replace github.com/theconsensuslabs/noalloc => "+here+"\n")
	writeFile(t, filepath.Join(dir, "go.sum"), string(sum))
	var src strings.Builder
	src.WriteString("package equiv\n\nimport (\n\t\"encoding/base64\"\n\t\"encoding/hex\"\n\t\"strconv\"\n\n" +
		"\tnofmt \"github.com/theconsensuslabs/noalloc/fmt\"\n" +
		"\tnourl \"github.com/theconsensuslabs/noalloc/net/url\"\n)\n\n" +
		"var _, _, _ = base64.StdEncoding, hex.AppendEncode, strconv.AppendInt\nvar _, _ = nofmt.S, nourl.AppendQueryEscaped\n")
	seen := map[string]bool{}
	var names []string
	for _, use := range uses {
		if !seen[use] {
			seen[use] = true
			names = append(names, use)
		}
	}
	slices.Sort(names)
	for i, use := range names {
		call, ok := replacementCalls[use]
		if !ok {
			t.Errorf("equivalents.txt names %s, which replacementCalls has no call for", use)
			continue
		}
		fmt.Fprintf(&src, "\n//noalloc:append\nfunc Replacement%d(dst []byte, s string, n int, b []byte) []byte {\n\t%s\n}\n", i, call)
	}
	writeFile(t, filepath.Join(dir, "equiv.go"), src.String())
	res, err := Check(Config{Dir: dir, Patterns: []string{"."}, Module: "equiv", Root: dir,
		SourceModules: []string{"github.com/theconsensuslabs/noalloc/fmt", "github.com/theconsensuslabs/noalloc/net/url"},
		Allow:         strings.Split(Allowlist, "\n"), SummaryCache: summaryCacheDir})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Roots) < len(names) {
		t.Errorf("checked %d roots, want one for each of %d replacements", len(res.Roots), len(names))
	}
	for _, f := range res.Findings {
		t.Errorf("a replacement allocates: %s", f)
	}
}

// TestEachReplacementWritesTheSameBytes runs one table of inputs through each
// function the Equivalents list names and its replacement.
func TestEachReplacementWritesTheSameBytes(t *testing.T) {
	strs := []string{"", "a+b", "a b&c=d/é", "<script>'\"", "\x00\xff", "日本語 ?#%"}
	ints := []int{0, -1, 42, 1 << 40, -(1 << 62)}
	pairs := map[string]func(s string, n int) (string, string){
		"strconv.Itoa": func(_ string, n int) (string, string) {
			return strconv.Itoa(n), string(strconv.AppendInt(nil, int64(n), 10))
		},
		"strconv.FormatInt": func(_ string, n int) (string, string) {
			return strconv.FormatInt(int64(n), 10), string(strconv.AppendInt(nil, int64(n), 10))
		},
		"strconv.FormatUint": func(_ string, n int) (string, string) {
			return strconv.FormatUint(uint64(n), 10), string(strconv.AppendUint(nil, uint64(n), 10))
		},
		"strconv.FormatFloat": func(_ string, n int) (string, string) {
			return strconv.FormatFloat(float64(n)/3, 'g', -1, 64), string(strconv.AppendFloat(nil, float64(n)/3, 'g', -1, 64))
		},
		"strconv.Quote": func(s string, _ int) (string, string) {
			return strconv.Quote(s), string(strconv.AppendQuote(nil, s))
		},
		"encoding/hex.EncodeToString": func(s string, _ int) (string, string) {
			return hex.EncodeToString([]byte(s)), string(hex.AppendEncode(nil, []byte(s)))
		},
		"(*encoding/base64.Encoding).EncodeToString": func(s string, _ int) (string, string) {
			return base64.StdEncoding.EncodeToString([]byte(s)), string(base64.StdEncoding.AppendEncode(nil, []byte(s)))
		},
		"net/url.QueryEscape": func(s string, _ int) (string, string) {
			return url.QueryEscape(s), string(nourl.AppendQueryEscaped(nil, s))
		},
		"fmt.Sprintf": func(s string, n int) (string, string) {
			return fmt.Sprintf("%q %5d", s, n), string(nofmt.Appendf(nil, "%q %5d", nofmt.S(s), nofmt.I(n)))
		},
		"fmt.Sprint": func(s string, n int) (string, string) {
			return fmt.Sprint(s, n, n), string(nofmt.Append(nil, nofmt.S(s), nofmt.I(n), nofmt.I(n)))
		},
		"fmt.Sprintln": func(s string, n int) (string, string) {
			return fmt.Sprintln(s, n), string(nofmt.Appendln(nil, nofmt.S(s), nofmt.I(n)))
		},
		"fmt.Appendf": func(s string, n int) (string, string) {
			return string(fmt.Appendf([]byte("x"), "%s=%x", s, n)), string(nofmt.Appendf([]byte("x"), "%s=%x", nofmt.S(s), nofmt.I(n)))
		},
		"fmt.Append": func(s string, n int) (string, string) {
			return string(fmt.Append(nil, n, s)), string(nofmt.Append(nil, nofmt.I(n), nofmt.S(s)))
		},
		"fmt.Appendln": func(s string, n int) (string, string) {
			return string(fmt.Appendln(nil, n, s)), string(nofmt.Appendln(nil, nofmt.I(n), nofmt.S(s)))
		},
		"fmt.Fprintf": func(s string, n int) (string, string) {
			var w strings.Builder
			fmt.Fprintf(&w, "%-6s|%+d", s, n)
			return w.String(), string(nofmt.Appendf(nil, "%-6s|%+d", nofmt.S(s), nofmt.I(n)))
		},
		"fmt.Fprint": func(s string, n int) (string, string) {
			var w strings.Builder
			fmt.Fprint(&w, s, n)
			return w.String(), string(nofmt.Append(nil, nofmt.S(s), nofmt.I(n)))
		},
		"fmt.Fprintln": func(s string, n int) (string, string) {
			var w strings.Builder
			fmt.Fprintln(&w, s, n)
			return w.String(), string(nofmt.Appendln(nil, nofmt.S(s), nofmt.I(n)))
		},
	}
	uses, err := ParseEquivalents(strings.Split(Equivalents, "\n"))
	if err != nil {
		t.Fatal(err)
	}
	for fn := range uses {
		pair, ok := pairs[fn]
		if !ok {
			t.Errorf("equivalents.txt lists %s, which has no pair to compare", fn)
			continue
		}
		for _, s := range strs {
			for _, n := range ints {
				if std, ours := pair(s, n); std != ours {
					t.Errorf("%s of %q and %d: %q, but its replacement writes %q", fn, s, n, std, ours)
				}
			}
		}
	}
}
