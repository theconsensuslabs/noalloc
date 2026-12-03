package noalloc

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// finding is one allocation of fn on its own line, in group.
func finding(group, fn, reason, source string) Finding {
	return Finding{File: "a.go", Line: 1, Source: source, Func: fn, Group: group, Reasons: []string{reason}}
}

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestARatchetOnlyShrinks runs a ratchet over two baselines through a change:
// a line still allocating, one fixed, one new, and one that another group's
// roots now reach. Prune refuses while the new one is unlisted, then drops the
// fixed line and moves the other, after which the lists hold exactly what is
// found. It runs with and without an owner column.
func TestARatchetOnlyShrinks(t *testing.T) {
	for _, owned := range []bool{false, true} {
		t.Run(map[bool]string{false: "no owner", true: "owner"}[owned], func(t *testing.T) {
			dir := t.TempDir()
			r := Ratchet{Baselines: []Baseline{{"a", filepath.Join(dir, "a.txt")}, {"b", filepath.Join(dir, "b.txt")}},
				Header: "# header\n"}
			prefix := ""
			if owned {
				r.Owner = func(string) string { return "found owner" }
				prefix = "listed owner | "
			}
			writeFile(t, r.Baselines[0].File, "# header\n"+prefix+"a.go | f | map write | m[k]=v\n"+prefix+"a.go | f | go statement | go g()\n")
			writeFile(t, r.Baselines[1].File, "# header\n"+prefix+"a.go | h | make chan | make(chan int)\n")
			res := &Result{Findings: []Finding{
				finding("a", "f", "map write", "m[k]=v"),
				finding("a", "h", "make chan", "make(chan int)"),
				finding("a", "n", "string concatenation", "s+t"),
				finding("", "ungrouped", "map write", "x[k]=v"),
			}}
			d, err := r.Compare(res)
			if err != nil {
				t.Fatal(err)
			}
			a, b := d.Baselines[0], d.Baselines[1]
			if len(a.Added) != 1 || a.Added[0].Func != "n" || len(a.Stale) != 1 || a.Stale[0].Func != "f" ||
				a.Stale[0].Reason != "go statement" || len(b.Added) != 0 || len(b.Stale) != 0 {
				t.Fatalf("a added %v stale %v, b added %v stale %v; want n added and f's go statement stale in a", a.Added, a.Stale, b.Added, b.Stale)
			}
			if len(d.Moves) != 1 || d.Moves[0].From != 1 || d.Moves[0].To != 0 || d.Moves[0].Line.Func != "h" {
				t.Fatalf("moves %+v, want h from b to a", d.Moves)
			}
			if owned && (a.Added[0].Owner != "found owner" || d.Moves[0].Line.Owner != "listed owner") {
				t.Errorf("owners %q and %q, want a new line owned as found and a move as listed", a.Added[0].Owner, d.Moves[0].Line.Owner)
			}
			if d.Clean() {
				t.Error("Clean with a line added, one stale, and one moved")
			}
			if err := r.Prune(d); err == nil {
				t.Fatal("Prune wrote the baselines with an allocation in none of them")
			}

			res.Findings = slices.DeleteFunc(res.Findings, func(f Finding) bool { return f.Func == "n" })
			if d, err = r.Compare(res); err != nil {
				t.Fatal(err)
			}
			if err := r.Prune(d); err != nil {
				t.Fatal(err)
			}
			want := "# header\n" + prefix + "a.go | f | map write | m[k]=v\n" + prefix + "a.go | h | make chan | make(chan int)\n"
			if got := readFile(t, r.Baselines[0].File); got != want {
				t.Errorf("a.txt after Prune:\n%s\nwant:\n%s", got, want)
			}
			if got := readFile(t, r.Baselines[1].File); got != "# header\n" {
				t.Errorf("b.txt after Prune:\n%s\nwant the header alone", got)
			}
			if d, err = r.Compare(res); err != nil {
				t.Fatal(err)
			}
			if !d.Clean() {
				t.Errorf("not Clean after Prune: %+v", d)
			}
		})
	}
}

// A line whose text changed, with its function, reason, and count the same,
// is not drift: the ratchet holds counts, and the text is for the reader.
// Another line of the same reason in the same function still is.
func TestARewordedLineIsNotDrift(t *testing.T) {
	r := Ratchet{Baselines: []Baseline{{"a", filepath.Join(t.TempDir(), "a.txt")}}}
	writeFile(t, r.Baselines[0].File, "a.go | f | map write | h.Set(k,v)\n")
	d, err := r.Compare(&Result{Findings: []Finding{finding("a", "f", "map write", "h[k]=v")}})
	if err != nil {
		t.Fatal(err)
	}
	if !d.Clean() || len(d.Baselines[0].Restated) != 1 {
		t.Errorf("a reworded line drifted: added %v, stale %v, restated %v", d.Baselines[0].Added, d.Baselines[0].Stale,
			d.Baselines[0].Restated)
	}
	d, err = r.Compare(&Result{Findings: []Finding{finding("a", "f", "map write", "h[k]=v"),
		finding("a", "f", "map write", "g[k]=v")}})
	if err != nil {
		t.Fatal(err)
	}
	if d.Clean() || len(d.Baselines[0].Added) != 1 {
		t.Errorf("a second map write in f is not drift: added %v", d.Baselines[0].Added)
	}
}

// TestARatchetRestatesAStatementWhoseTextChanged checks that Restate gives a
// listed line the new text of its statement, after which nothing drifts.
func TestARatchetRestatesAStatementWhoseTextChanged(t *testing.T) {
	r := Ratchet{Baselines: []Baseline{{"a", filepath.Join(t.TempDir(), "a.txt")}}}
	writeFile(t, r.Baselines[0].File, "a.go | f | map write | h.Set(k,v)\n")
	res := &Result{Findings: []Finding{finding("a", "f", "map write", "h[k]=v")}}
	d, err := r.Compare(res)
	if err != nil {
		t.Fatal(err)
	}
	got, err := r.Restate(d)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Old.Source != "h.Set(k,v)" || got[0].New.Source != "h[k]=v" {
		t.Fatalf("restated %+v, want h.Set(k,v) as h[k]=v", got)
	}
	if d, err = r.Compare(res); err != nil {
		t.Fatal(err)
	}
	if !d.Clean() {
		t.Errorf("not Clean after Restate: %+v", d)
	}
}

// TestARatchetNamesAMalformedLine checks that a baseline line with the wrong
// number of fields is an error naming its file and line, with an owner column
// and without one.
func TestARatchetNamesAMalformedLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.txt")
	writeFile(t, path, "# header\na.go | f | map write\n")
	for _, r := range []Ratchet{{}, {Owner: func(string) string { return "o" }}} {
		r.Baselines = []Baseline{{"a", path}}
		if _, err := r.Compare(&Result{}); err == nil || !strings.Contains(err.Error(), path+":2:") {
			t.Errorf("Compare = %v, want an error at %s:2", err, path)
		}
	}
}

// TestARatchetHoldsExemptionsToTheirList checks the exemptions list both ways
// and each reason's kind, and that WriteExemptions brings the list level.
func TestARatchetHoldsExemptionsToTheirList(t *testing.T) {
	r := Ratchet{Exemptions: filepath.Join(t.TempDir(), "exemptions.txt"), ExemptionsHeader: "# exemptions\n",
		Kinds: []string{"cursor"}}
	writeFile(t, r.Exemptions, "# exemptions\na.go: f: cursor: kept\na.go: g: cursor: removed\n")
	res := &Result{Exemptions: []Exemption{
		{File: "a.go", Func: "f", Reason: "cursor: kept"},
		{File: "a.go", Func: "h", Reason: "response: new"},
	}}
	d, err := r.Compare(res)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(d.Unlisted, []string{"a.go: h: response: new"}) || !slices.Equal(d.Gone, []string{"a.go: g: cursor: removed"}) ||
		len(d.Unkinded) != 1 || d.Unkinded[0].Func != "h" {
		t.Fatalf("unlisted %q, gone %q, unkinded %v; want h unlisted and of no kind, g gone", d.Unlisted, d.Gone, d.Unkinded)
	}
	if err := r.WriteExemptions(res); err != nil {
		t.Fatal(err)
	}
	if got, want := readFile(t, r.Exemptions), "# exemptions\na.go: f: cursor: kept\na.go: h: response: new\n"; got != want {
		t.Errorf("list after WriteExemptions:\n%s\nwant:\n%s", got, want)
	}
	r.Kinds = nil
	if d, err = r.Compare(res); err != nil {
		t.Fatal(err)
	}
	if !d.Clean() {
		t.Errorf("not Clean after WriteExemptions with any kind allowed: %+v", d)
	}
}

// A baseline line pairs with an allocation of the same file, function, and
// statement whose escape differs only in a predeclared type's name, and
// Restate gives the line the new reason. A different site, escape kind, or
// name other than a predeclared type does not pair.
func TestAnEscapeWhoseTypeChangedIsRestated(t *testing.T) {
	const old = "escapes: struct { R [][3]int }{...} escapes to heap"
	retyped := finding("a", "f", "escapes: struct { R [][3]int32 }{...} escapes to heap", "}{p.r})")
	for _, c := range []struct {
		name  string
		found Finding
		pairs bool
	}{
		{"int becomes int32", retyped, true},
		{"in another function", finding("a", "g", retyped.Reasons[0], "}{p.r})"), false},
		{"at another statement", finding("a", "f", retyped.Reasons[0], "}{p.s})"), false},
		{"another escape kind", finding("a", "f", "escapes: moved to heap: R", "}{p.r})"), false},
		{"a field renamed", finding("a", "f", "escapes: struct { S [][3]int }{...} escapes to heap", "}{p.r})"), false},
		{"a named type", finding("a", "f", "escapes: struct { R [][3]rows }{...} escapes to heap", "}{p.r})"), false},
	} {
		testRetype(t, c.name, old, c.found, c.pairs)
	}
	// A predeclared name outside a type's place is a name, and changing it
	// changes what allocates.
	for _, c := range []struct{ name, old, new string }{
		{"a field named as a type", "escapes: struct { int [][3]int }{...} escapes to heap",
			"escapes: struct { string [][3]int }{...} escapes to heap"},
		{"a field after another", "escapes: struct { A int; int int }{...} escapes to heap",
			"escapes: struct { A int; string int }{...} escapes to heap"},
		{"a struct tag", `escapes: struct { R [][3]int "json:\"int\"" }{...} escapes to heap`,
			`escapes: struct { R [][3]int "json:\"int32\"" }{...} escapes to heap`},
		{"a name after a word in a tag", `escapes: struct { R int "db:\"a int\"" }{...} escapes to heap`,
			`escapes: struct { R int "db:\"a int32\"" }{...} escapes to heap`},
		{"a variable", "escapes: moved to heap: int", "escapes: moved to heap: int32"},
		{"an escaping value", "escapes: int escapes to heap", "escapes: int32 escapes to heap"},
	} {
		testRetype(t, c.name, c.old, finding("a", "f", c.new, "}{p.r})"), false)
	}
	for _, c := range []struct{ name, old, new string }{
		{"a field's type", "escapes: struct { R int }{...} escapes to heap", "escapes: struct { R int64 }{...} escapes to heap"},
		{"a map's key and element", "escapes: map[string]int{...} escapes to heap", "escapes: map[byte]uint{...} escapes to heap"},
		{"a pointer", "escapes: new(*int) escapes to heap", "escapes: new(*int32) escapes to heap"},
	} {
		testRetype(t, c.name, c.old, finding("a", "f", c.new, "}{p.r})"), true)
	}
}

// testRetype checks whether found pairs with a baseline line of f at "}{p.r})"
// for the reason old, and that Restate then records found's reason.
func testRetype(t *testing.T, name, old string, found Finding, pairs bool) {
	t.Run(name, func(t *testing.T) {
		r := Ratchet{Baselines: []Baseline{{"a", filepath.Join(t.TempDir(), "a.txt")}}}
		writeFile(t, r.Baselines[0].File, "a.go | f | "+old+" | }{p.r})\n")
		res := &Result{Findings: []Finding{found}}
		d, err := r.Compare(res)
		if err != nil {
			t.Fatal(err)
		}
		b := d.Baselines[0]
		if paired := len(b.Restated) == 1 && len(b.Added) == 0 && len(b.Stale) == 0; paired != pairs {
			t.Fatalf("paired %v, want %v: restated %v, added %v, stale %v", paired, pairs, b.Restated, b.Added, b.Stale)
		}
		if !pairs {
			return
		}
		if got := b.Restated[0].String(); !strings.Contains(got, found.Reasons[0]) {
			t.Errorf("restatement reads %q, which does not name the new reason %q", got, found.Reasons[0])
		}
		if _, err := r.Restate(d); err != nil {
			t.Fatal(err)
		}
		want := "a.go | f | " + found.Reasons[0] + " | }{p.r})\n"
		if got := readFile(t, r.Baselines[0].File); got != want {
			t.Errorf("baseline after Restate:\n%s\nwant:\n%s", got, want)
		}
		if d, err = r.Compare(res); err != nil {
			t.Fatal(err)
		}
		if !d.Clean() || len(d.Baselines[0].Restated) != 0 {
			t.Errorf("after Restate: clean %v, restated %v", d.Clean(), d.Baselines[0].Restated)
		}
	})
}

// restated pairs as many lines as can be paired, whatever order or baseline
// they are in, and pairs across baselines no more than it must: every drift of
// up to three stale and three new lines of one function in two baselines,
// drawn from two statements, a retyped escape, and a reason of another kind,
// pairs as many as a brute-force matching does, with as few pairs crossing
// baselines as the best of those matchings, forward and reversed.
func TestRestatedPairsAsManyLinesAsCanBePaired(t *testing.T) {
	type at struct {
		l Line
		b int
	}
	var pool []at
	for _, reason := range []string{"escapes: struct { R [][3]int }{...} escapes to heap",
		"escapes: struct { R [][3]int32 }{...} escapes to heap", "map write"} {
		for _, source := range []string{"a1", "a2"} {
			for b := range 2 {
				pool = append(pool, at{Line{File: "a.go", Func: "f", Reason: reason, Source: source}, b})
			}
		}
	}
	var subsets [][]at
	for mask := 0; mask < 1<<len(pool); mask++ {
		var set []at
		for i, l := range pool {
			if mask&(1<<i) != 0 {
				set = append(set, l)
			}
		}
		if len(set) <= 3 {
			subsets = append(subsets, set)
		}
	}
	pairable := func(s, l Line) bool {
		return s.Reason == l.Reason || (s.Source == l.Source && retyped(s.Reason, l.Reason))
	}
	// best is the most pairs, then the fewest of them across baselines, then
	// the most that keep their statement, so a retype stays with its own line.
	type score struct{ pairs, across, kept int }
	better := func(x, y score) bool {
		return x.pairs > y.pairs || x.pairs == y.pairs && (x.across < y.across || x.across == y.across && x.kept > y.kept)
	}
	var best func(stale, added []at) score
	best = func(stale, added []at) score {
		if len(added) == 0 {
			return score{}
		}
		top := best(stale, added[1:])
		for j, s := range stale {
			if pairable(s.l, added[0].l) {
				x := best(slices.Delete(slices.Clone(stale), j, j+1), added[1:])
				x.pairs++
				if s.b != added[0].b {
					x.across++
				}
				if s.l.Source == added[0].l.Source {
					x.kept++
				}
				if better(x, top) {
					top = x
				}
			}
		}
		return top
	}
	split := func(set []at) [][]Line {
		out := make([][]Line, 2)
		for _, x := range set {
			out[x.b] = append(out[x.b], x.l)
		}
		return out
	}
	cases, crossing := 0, 0
	for _, stale := range subsets {
		for _, added := range subsets {
			if slices.ContainsFunc(stale, func(s at) bool { return slices.ContainsFunc(added, func(a at) bool { return a.l == s.l }) }) {
				continue
			}
			want := best(stale, added)
			for _, reversed := range []bool{false, true} {
				st, ad := slices.Clone(stale), slices.Clone(added)
				if reversed {
					slices.Reverse(st)
					slices.Reverse(ad)
				}
				sts, ads := split(st), split(ad)
				pairs := restated(ads, sts)
				got := score{pairs: len(pairs)}
				for _, p := range pairs {
					if !pairable(p.old, p.new) {
						t.Fatalf("paired %v with %v", p.old, p.new)
					}
					if p.from != p.to {
						got.across++
					}
					if p.old.Source == p.new.Source {
						got.kept++
					}
				}
				left := len(sts[0]) + len(sts[1]) + len(ads[0]) + len(ads[1])
				if got != want || left+2*len(pairs) != len(stale)+len(added) {
					t.Fatalf("stale %v, added %v (reversed %v): %+v, want %+v", stale, added, reversed, got, want)
				}
			}
			cases++
			if want.across > 0 {
				crossing++
			}
		}
	}
	if cases < 10000 || crossing < 1000 {
		t.Fatalf("control: %d drifts checked, %d of them pairing across baselines", cases, crossing)
	}
}

// A line listed in one baseline and found restated under another group's
// roots is a restatement that moves: Compare is not clean, and Restate gives
// the line its new text in the baseline that finds it, keeping its owner, after
// which the lists hold exactly what is found. A reworded statement and a retyped
// escape both carry the move.
func TestARestatedLineMovesBetweenBaselines(t *testing.T) {
	for _, c := range []struct{ name, listed, found, source, foundSource string }{
		{"reworded", "map write", "map write", "h.Set(k,v)", "h[k]=v"},
		{"retyped", "escapes: struct { R int }{...} escapes to heap", "escapes: struct { R int64 }{...} escapes to heap",
			"}{p.r})", "}{p.r})"},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			r := Ratchet{Baselines: []Baseline{{"a", filepath.Join(dir, "a.txt")}, {"b", filepath.Join(dir, "b.txt")}},
				Header: "# header\n", Owner: func(string) string { return "found owner" }}
			writeFile(t, r.Baselines[0].File, "# header\n")
			writeFile(t, r.Baselines[1].File, "# header\nlisted owner | a.go | f | "+c.listed+" | "+c.source+"\n")
			res := &Result{Findings: []Finding{finding("a", "f", c.found, c.foundSource)}}
			d, err := r.Compare(res)
			if err != nil {
				t.Fatal(err)
			}
			if d.Clean() {
				t.Error("Clean with a line listed in b and found under a")
			}
			got, err := r.Restate(d)
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != 1 || got[0].MovesTo != r.Baselines[0].File || !strings.Contains(got[0].String(), "moves to "+r.Baselines[0].File) {
				t.Errorf("restated %v, want one line moving to a.txt", got)
			}
			want := "# header\nlisted owner | a.go | f | " + c.found + " | " + c.foundSource + "\n"
			if got := readFile(t, r.Baselines[0].File); got != want {
				t.Errorf("a.txt after Restate:\n%s\nwant:\n%s", got, want)
			}
			if got := readFile(t, r.Baselines[1].File); got != "# header\n" {
				t.Errorf("b.txt after Restate:\n%s\nwant the header alone", got)
			}
			if d, err = r.Compare(res); err != nil {
				t.Fatal(err)
			}
			if !d.Clean() || len(d.Baselines[0].Restated)+len(d.Baselines[1].Restated) != 0 {
				t.Errorf("not Clean after Restate: %+v", d)
			}
		})
	}
}

// Reworded lines of one function and reason pair in the order they are listed,
// the first listed with the first found, so what -restate reports pairs each
// statement with its own rewording.
func TestRewordedLinesPairInOrder(t *testing.T) {
	for n := 1; n <= 4; n++ {
		var stale, added []Line
		for i := range n {
			stale = append(stale, Line{File: "a.go", Func: "f", Reason: "map write", Source: fmt.Sprintf("h.Set(k%d,v)", i)})
			added = append(added, Line{File: "a.go", Func: "f", Reason: "map write", Source: fmt.Sprintf("h[k%d]=v", i)})
		}
		pairs := restated([][]Line{added}, [][]Line{stale})
		if len(pairs) != n {
			t.Fatalf("%d lines: %d pairs", n, len(pairs))
		}
		for _, p := range pairs {
			if strings.TrimPrefix(p.old.Source, "h.Set(") != strings.Replace(strings.TrimPrefix(p.new.Source, "h["), "]=v", ",v)", 1) {
				t.Errorf("%d lines: %q paired with %q", n, p.old.Source, p.new.Source)
			}
		}
	}
}

// Compare's pairing work grows only with what can pair: a function that gains
// lines and lists none checks nothing, and one that lists a single line checks
// each new line against it a bounded number of times, at 1x, 4x, and 16x.
func TestPairingWorkGrowsOnlyWithWhatCanPair(t *testing.T) {
	for _, listed := range []int{0, 1} {
		var perLine []float64
		for _, n := range []int{25, 100, 400} {
			r := Ratchet{Baselines: []Baseline{{"a", filepath.Join(t.TempDir(), "a.txt")}}}
			body := ""
			for i := range listed {
				body += fmt.Sprintf("a.go | f | map write | h.Set(old%d,v)\n", i)
			}
			writeFile(t, r.Baselines[0].File, body)
			res := &Result{}
			for i := range n {
				f := finding("a", "f", "map write", fmt.Sprintf("h[k%d]=v", i))
				f.Line = i + 1
				res.Findings = append(res.Findings, f)
			}
			before := pairChecks.Load()
			if _, err := r.Compare(res); err != nil {
				t.Fatal(err)
			}
			checks := pairChecks.Load() - before
			if listed == 0 && checks != 0 {
				t.Errorf("%d new lines and none listed: %d pairing checks, want 0", n, checks)
			}
			perLine = append(perLine, float64(checks)/float64(n))
		}
		t.Logf("%d listed: pairing checks per new line %.1f, %.1f, and %.1f at 1x, 4x, and 16x", listed, perLine[0], perLine[1], perLine[2])
		if listed == 1 && perLine[2] > 2*perLine[0] {
			t.Errorf("one line listed: pairing checks per new line %.1f, %.1f, and %.1f at 1x, 4x, and 16x, want flat", perLine[0], perLine[1], perLine[2])
		}
	}
}
