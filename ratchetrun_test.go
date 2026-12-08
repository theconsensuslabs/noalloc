package noalloc

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestRatchetFailsOnWhatTidyCannotDelete runs each kind of drift through
// Judge and, where it passes, through a tidying Run against small lists: what a
// person must review fails, and every list tidy writes holds only lines it
// read, as many times or fewer, after which the same tree passes with nothing
// left to tidy.
func TestRatchetFailsOnWhatTidyCannotDelete(t *testing.T) {
	const (
		fEsc  = "f.go | F | escapes | x=&T{}"
		fMap  = "f.go | F | map write | m[k]=v"
		gEsc  = "f.go | G | escapes | y=&U{}"
		cover = "f.go: H: cache fill: kept\n\tF: map write\n\tG: escapes"
	)
	finding := func(group, line string) Finding {
		f := strings.Split(line, " | ")
		return Finding{Group: group, File: f[0], Func: f[1], Reasons: []string{f[2]}, Source: f[3]}
	}
	exemption := func(reason string, covers ...string) Exemption {
		return Exemption{File: "f.go", Func: "H", Reason: reason, Covers: covers, Reached: true}
	}
	base := func() *Result {
		return &Result{
			Findings:   []Finding{finding("g", fEsc), finding("g", fMap), finding("g", gEsc)},
			Exemptions: []Exemption{exemption("cache fill: kept", "F: map write", "G: escapes")},
		}
	}
	cases := []struct {
		name string
		edit func(*Result)
		pass bool
	}{
		{"unchanged", func(*Result) {}, true},
		{"a line fixed", func(r *Result) { r.Findings = r.Findings[:2] }, true},
		{"a new line", func(r *Result) { r.Findings = append(r.Findings, finding("g", "f.go | K | escapes | z=&V{}")) }, false},
		{"a new line beside a fixed one", func(r *Result) { r.Findings[0] = finding("g", "f.go | F | escapes | z=&V{}") }, false},
		{"a second copy of a listed line", func(r *Result) { r.Findings = append(r.Findings, finding("g", gEsc)) }, false},
		{"a line moved to another baseline", func(r *Result) { r.Findings[2].Group = "h" }, true},
		{"an exemption covering less", func(r *Result) { r.Exemptions[0].Covers = []string{"F: map write"} }, true},
		{"an exemption covering nothing", func(r *Result) { r.Exemptions[0].Covers = nil }, true},
		{"an exemption covering a new function", func(r *Result) {
			r.Exemptions[0].Covers = append(r.Exemptions[0].Covers, "K: calls fmt.Sprint")
		}, false},
		{"an exemption covering a listed line twice", func(r *Result) {
			r.Exemptions[0].Covers = append(r.Exemptions[0].Covers, "G: escapes")
		}, false},
		{"an exemption gone", func(r *Result) { r.Exemptions = nil }, true},
		{"a new exemption", func(r *Result) {
			r.Exemptions = append(r.Exemptions, exemption("response: the page", "F: escapes"))
		}, false},
		{"an exemption naming no allowed kind", func(r *Result) { r.Exemptions[0].Reason = "because: kept" }, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			r := &Ratchet{
				Baselines:        []Baseline{{Group: "g", File: filepath.Join(dir, "g.txt")}, {Group: "h", File: filepath.Join(dir, "h.txt")}},
				Header:           "# baseline\n",
				Exemptions:       filepath.Join(dir, "exemptions.txt"),
				ExemptionsHeader: "# exemptions\n",
				Kinds:            []string{"cache fill", "response"},
			}
			read := map[string]string{
				r.Baselines[0].File: r.Header + fEsc + "\n" + fMap + "\n" + gEsc + "\n",
				r.Baselines[1].File: r.Header,
				r.Exemptions:        r.ExemptionsHeader + cover + "\n",
			}
			for path, body := range read {
				if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			res := base()
			c.edit(res)
			d, err := r.Compare(res)
			if err != nil {
				t.Fatal(err)
			}
			failures, _ := r.Judge(d)
			if pass := len(failures) == 0; pass != c.pass {
				t.Fatalf("passes %v, want %v; failures %q", pass, c.pass, failures)
			}
			if !c.pass {
				return
			}
			if _, err := r.Run(res, RatchetRun{Tidy: true}); err != nil {
				t.Fatalf("tidy: %v", err)
			}
			wrote := map[string]int{}
			for path, body := range read {
				b, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				for _, e := range testEntries(string(b)) {
					wrote[e]++
				}
				for _, e := range testEntries(body) {
					wrote[e]--
				}
			}
			for e, n := range wrote {
				// A moved line leaves one baseline for another, so a baseline
				// line is counted across both.
				if n > 0 {
					t.Errorf("tidy wrote %q %d more times than the lists held it", e, n)
				}
			}
			if d, err = r.Compare(res); err != nil {
				t.Fatal(err)
			}
			failures, notes := r.Judge(d)
			notes = slices.DeleteFunc(notes, func(n string) bool { return strings.Contains(n, "exempts nothing") })
			if len(failures)+len(notes) > 0 {
				t.Errorf("after tidy: failures %q, notes %q", failures, notes)
			}
		})
	}
}

// entries are the lines of a list, each indented line joined to the entry
// above it, so a covered allocation counts once for each exemption it is under.
func testEntries(list string) []string {
	var out []string
	head := ""
	for _, l := range strings.Split(list, "\n") {
		switch {
		case l == "" || strings.HasPrefix(l, "#"):
		case strings.HasPrefix(l, "\t"):
			out = append(out, head+"\n"+l)
		default:
			head = l
			out = append(out, l)
		}
	}
	return out
}

// TestAddWritesOnlyTheLinesNoBaselineLists runs AddLines over each kind
// of drift: it adds a line for each new allocation, at its sorted place in its
// own baseline, keeps every row the file had byte for byte and in order, and
// leaves what other flags own (a restated line, a stale one) to fail or note
// as before. With nothing to add it does not write at all.
func TestAddWritesOnlyTheLinesNoBaselineLists(t *testing.T) {
	const (
		fEsc = "f.go | F | escapes | x=&T{}"
		fMap = "f.go | F | map write | m[k]=v"
		gEsc = "f.go | G | escapes | y=&U{}"
		eNew = "f.go | E | escapes | w=&S{}"
		kNew = "f.go | K | escapes | z=&V{}"
	)
	finding := func(group, line string) Finding {
		f := strings.Split(line, " | ")
		return Finding{Group: group, File: f[0], Func: f[1], Reasons: []string{f[2]}, Source: f[3]}
	}
	cases := []struct {
		name string
		edit func(*Result)
		// adds is each baseline's lines -add writes; fails whether the
		// ratchet fails after it.
		adds  [2][]string
		fails bool
	}{
		{"unchanged", func(*Result) {}, [2][]string{}, false},
		{"a new line sorting first", func(r *Result) { r.Findings = append(r.Findings, finding("g", eNew)) },
			[2][]string{{eNew}}, false},
		{"a new line sorting last", func(r *Result) { r.Findings = append(r.Findings, finding("g", kNew)) },
			[2][]string{{kNew}}, false},
		{"two new lines at one place", func(r *Result) {
			r.Findings = append(r.Findings, finding("g", kNew), finding("g", "f.go | J | escapes | v=&R{}"))
		}, [2][]string{{"f.go | J | escapes | v=&R{}", kNew}}, false},
		{"a second copy of a listed line", func(r *Result) { r.Findings = append(r.Findings, finding("g", gEsc)) },
			[2][]string{{gEsc}}, false},
		{"a new line in the other baseline", func(r *Result) { r.Findings = append(r.Findings, finding("h", kNew)) },
			[2][]string{nil, {kNew}}, false},
		{"a line fixed", func(r *Result) { r.Findings = r.Findings[:2] }, [2][]string{}, false},
		{"a listed line restated", func(r *Result) { r.Findings[0] = finding("g", "f.go | F | escapes | x=&T{n}") },
			[2][]string{}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			r := &Ratchet{
				Baselines: []Baseline{{Group: "g", File: filepath.Join(dir, "g.txt")}, {Group: "h", File: filepath.Join(dir, "h.txt")}},
				Header:    "# baseline\n",
			}
			read := []string{
				r.Header + fEsc + "\n" + fMap + "\n# a note between lines\n\n" + gEsc + "\n",
				r.Header + "f.go | A | escapes | a=&A{}\n",
			}
			for i, b := range r.Baselines {
				if err := os.WriteFile(b.File, []byte(read[i]), 0o644); err != nil {
					t.Fatal(err)
				}
				if len(c.adds[i]) == 0 {
					// A write to a file with nothing to add fails the test.
					if err := os.Chmod(b.File, 0o444); err != nil {
						t.Fatal(err)
					}
				}
			}
			res := &Result{Findings: []Finding{finding("g", fEsc), finding("g", fMap), finding("g", gEsc),
				finding("h", "f.go | A | escapes | a=&A{}")}}
			c.edit(res)
			d, err := r.Compare(res)
			if err != nil {
				t.Fatal(err)
			}
			added, err := r.AddLines(d)
			if err != nil {
				t.Fatal(err)
			}
			if n := len(c.adds[0]) + len(c.adds[1]); len(added) != n {
				t.Errorf("added %q, want %d lines", added, n)
			}
			for i, b := range r.Baselines {
				body, err := os.ReadFile(b.File)
				if err != nil {
					t.Fatal(err)
				}
				rows := strings.SplitAfter(string(body), "\n")
				var kept, wrote []string
				for _, row := range rows {
					if slices.Contains(c.adds[i], strings.TrimSuffix(row, "\n")) && !slices.Contains(wrote, row) {
						wrote = append(wrote, row)
						continue
					}
					kept = append(kept, row)
				}
				if got := strings.Join(kept, ""); got != read[i] {
					t.Errorf("%s without the added lines:\n%s\nwant\n%s", b.File, got, read[i])
				}
				if len(wrote) != len(c.adds[i]) {
					t.Errorf("%s gained %q, want %q", b.File, wrote, c.adds[i])
				}
				var listed []Line
				for _, row := range rows {
					if f := strings.SplitN(strings.TrimSuffix(row, "\n"), " | ", 4); len(f) == 4 {
						listed = append(listed, Line{File: f[0], Func: f[1], Reason: f[2], Source: f[3]})
					}
				}
				if !slices.IsSortedFunc(listed, compareLines) {
					t.Errorf("%s is out of order:\n%s", b.File, body)
				}
			}
			if d, err = r.Compare(res); err != nil {
				t.Fatal(err)
			}
			failures, _ := r.Judge(d)
			if fails := len(failures) > 0; fails != c.fails {
				t.Errorf("after -add, fails %v, want %v: %q", fails, c.fails, failures)
			}
		})
	}
}

// A run limited to some files changes only their lines and exemptions: the
// other files' new allocations stay unlisted, their stale lines stay listed,
// and their exemptions keep the entries the list had. Unlimited, the same run
// changes both files.
func TestARunLimitedToFilesLeavesTheOthersListsAlone(t *testing.T) {
	const (
		fOld = "f.go | F | escapes | x=&T{}"
		gOld = "g.go | G | escapes | y=&U{}"
		fNew = "f.go | F2 | escapes | z=&V{}"
		gNew = "g.go | G2 | escapes | w=&S{}"
		fEx  = "f.go: H: setup: kept"
		gEx  = "g.go: J: setup: kept"
	)
	finding := func(line string) Finding {
		f := strings.Split(line, " | ")
		return Finding{Group: "g", File: f[0], Func: f[1], Reasons: []string{f[2]}, Source: f[3]}
	}
	for _, c := range []struct {
		name  string
		files func(string) bool
		// gChanged is whether g.go's lines and exemption changed.
		gChanged bool
	}{
		{"limited to f.go", FileSet([]string{"f.go"}), false},
		{"unlimited", nil, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			r := &Ratchet{
				Baselines:  []Baseline{{Group: "g", File: filepath.Join(dir, "g.txt")}},
				Exemptions: filepath.Join(dir, "exemptions.txt"),
			}
			write := func(path, body string) {
				if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			read := func(path string) string {
				b, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				return string(b)
			}
			write(r.Baselines[0].File, fOld+"\n"+gOld+"\n")
			write(r.Exemptions, fEx+"\n"+gEx+"\n")
			// Both old lines are fixed, both files have a new one, and both
			// exemptions now cover a line.
			res := &Result{
				Findings: []Finding{finding(fNew), finding(gNew)},
				Exemptions: []Exemption{
					{File: "f.go", Func: "H", Reason: "setup: kept", Covers: []string{"F: escapes"}, Reached: true},
					{File: "g.go", Func: "J", Reason: "setup: kept", Covers: []string{"G: escapes"}, Reached: true},
				},
			}
			if _, err := r.Run(res, RatchetRun{Add: true, Update: true, Files: c.files}); err != nil {
				t.Fatal(err)
			}
			if _, err := r.Run(res, RatchetRun{Prune: !c.gChanged, Files: c.files}); err != nil {
				t.Fatal(err)
			}
			if c.gChanged {
				if _, err := r.Run(res, RatchetRun{Prune: true}); err != nil {
					t.Fatal(err)
				}
			}
			baseline, exemptions := read(r.Baselines[0].File), read(r.Exemptions)
			if !strings.Contains(baseline, fNew) || strings.Contains(baseline, fOld) {
				t.Errorf("f.go's lines were not updated:\n%s", baseline)
			}
			if !strings.Contains(exemptions, fEx+"\n\tF: escapes") {
				t.Errorf("f.go's exemption was not updated:\n%s", exemptions)
			}
			gKept := strings.Contains(baseline, gOld) && !strings.Contains(baseline, gNew) &&
				strings.Contains(exemptions, gEx+"\n") && !strings.Contains(exemptions, gEx+"\n\tG: escapes")
			if gKept == c.gChanged {
				t.Errorf("g.go's lists changed %v, want %v:\n%s\n%s", !gKept, c.gChanged, baseline, exemptions)
			}
		})
	}
}
