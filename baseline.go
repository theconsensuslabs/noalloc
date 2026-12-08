package noalloc

import (
	"cmp"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"unicode"
	"unicode/utf8"
)

// Line is one reason a line of a function allocates, as a baseline lists it.
// Its key is its file, function, reason, and the line's tokens, never the
// line's number or an SSA register, so edits elsewhere in a file leave it
// alone. A line whose key repeats in one function is listed once for each time
// it does. A baseline holds a function to how many of its lines allocate for
// each reason; the tokens say which lines, for whoever reads it, and a line
// whose tokens changed, or whose escape names another predeclared type, is a
// Restatement rather than drift.
type Line struct {
	Owner, File, Func, Reason, Source string
	// Number is the line Check found it on. A baseline does not record it.
	Number int
	// Use is the replacement Ratchet.Equivalents names for the function the
	// line calls, if any. A baseline does not record it.
	Use string
}

// Key is the line as a baseline matches it.
func (l Line) Key() string { return l.File + " | " + l.Func + " | " + l.Reason + " | " + l.Source }

// String is the line as a baseline lists it.
func (l Line) String() string {
	if l.Owner == "" {
		return l.Key()
	}
	return l.Owner + " | " + l.Key()
}

// Baseline is the file listing the allocations a group's roots reach that are
// not fixed yet.
type Baseline struct {
	Group, File string
}

// Ratchet holds what Check finds to checked-in lists, so that allocations are
// only ever removed: each one found must be in its group's baseline, each line
// of a baseline must still allocate, and each exemption must be in the
// exemptions list.
type Ratchet struct {
	// Baselines lists each group's file. A finding in a group with none here
	// is not held to one.
	Baselines []Baseline
	// Owner names who owns a file, never empty, written as the first field of
	// each line; nil writes lines without one.
	Owner func(file string) string
	// Name rewrites a function's SSA name as the lines list it; nil keeps it.
	Name func(fn string) string
	// Header is written atop each baseline.
	Header string
	// Exemptions is the file listing each exemption by its Key; empty holds
	// exemptions to no list.
	Exemptions       string
	ExemptionsHeader string
	// Kinds are the words an exemption's reason must start with, before a
	// colon; nil allows any reason.
	Kinds []string
	// Equivalents are lines in the form of the Equivalents list, which name a
	// replacement that does not allocate for a function that does. A line
	// that calls one names its replacement as Use, and a reworded statement
	// that still calls it is added rather than restated, so editing the
	// statement means switching to the replacement.
	Equivalents []string
	// RequireEquivalents fails every line and exemption that calls a function
	// Equivalents names, listed or not.
	RequireEquivalents bool

	uses map[string]string
}

// Equivalents is the list checked in beside this file of functions that
// allocate, each with a replacement that does not. Each line is "function:
// replacement", both as SSA names them. Text after # is a comment.
//
//go:embed equivalents.txt
var Equivalents string

// ParseEquivalents reads lines in the form of the Equivalents list into a map
// from each function to its replacement. A function given two replacements
// is an error.
func ParseEquivalents(lines []string) (map[string]string, error) {
	out := map[string]string{}
	var bad []string
	for _, l := range lines {
		if i := strings.Index(l, "#"); i >= 0 {
			l = l[:i]
		}
		l = strings.TrimSpace(l)
		if l == "" {
			continue
		}
		fn, use, ok := strings.Cut(l, ": ")
		fn, use = strings.TrimSpace(fn), strings.TrimSpace(use)
		if !ok || fn == "" || use == "" || strings.Contains(fn, " ") || strings.Contains(use, " ") {
			bad = append(bad, l)
			continue
		}
		if was, dup := out[fn]; dup && was != use {
			bad = append(bad, l+" (also "+was+")")
			continue
		}
		out[fn] = use
	}
	if len(bad) > 0 {
		return nil, fmt.Errorf("an equivalents line names a function and its replacement, as \"function: replacement\": %s", strings.Join(bad, "; "))
	}
	return out, nil
}

// use is the replacement for the function reason says a line calls, or "".
func (r *Ratchet) use(reason string) string {
	fn, ok := strings.CutPrefix(reason, "calls ")
	if !ok || r.uses == nil {
		return ""
	}
	return r.uses[fn]
}

// parseEquivalents reads Equivalents once.
func (r *Ratchet) parseEquivalents() error {
	if r.uses != nil || r.Equivalents == nil {
		return nil
	}
	uses, err := ParseEquivalents(r.Equivalents)
	r.uses = uses
	return err
}

// Drift is how what Check found differs from the checked-in lists.
type Drift struct {
	// Baselines holds each baseline's difference, in Ratchet.Baselines order.
	Baselines []BaselineDrift
	// Moves are lines that left one baseline and turned up in another, because
	// another group's roots now reach them first. A move is in neither
	// baseline's Added or Stale.
	Moves []Move
	// Unlisted are exemptions the list lacks, Gone listed ones the tree no
	// longer has, each as its Entry, so an exemption whose coverage changed
	// is in both; Unkinded the exemptions whose reason starts with none of
	// Kinds; and Empty those of the module a root reaches that cover nothing.
	Unlisted, Gone []string
	Unkinded       []Exemption
	Empty          []Exemption
	// Replaceable are the lines found that call a function Equivalents
	// names, and ReplaceableExemptions the exemptions that cover such a
	// call, each held only under RequireEquivalents.
	Replaceable           []Line
	ReplaceableExemptions []Exemption
}

// BaselineDrift is how one baseline differs from what Check found.
type BaselineDrift struct {
	File string
	// Listed is what the file holds, Added what was found and is not listed,
	// and Stale what is listed and was not found. Restated are listed lines
	// paired with found ones that are the same allocation restated, as
	// restated pairs them, which are in neither Added nor Stale; a found line
	// can be another baseline's.
	Listed, Added, Stale []Line
	Restated             []Restatement
}

// Move is a line that left Drift.Baselines[From] for Drift.Baselines[To],
// keeping its owner.
type Move struct {
	Line     Line
	From, To int
}

// Restatement is a line whose statement's text changed, or whose escape now
// names another predeclared type, in the same function: Old as the baseline
// File lists it and New as Check found it. MovesTo is the baseline whose
// group found New when that is not File, and empty when it is.
type Restatement struct {
	File, MovesTo string
	Old, New      Line
}

// String is the line as the baseline lists it and what changed in it: its
// statement's text, or the type its escape names.
func (x Restatement) String() string {
	s := fmt.Sprintf("%s | %s | %s at %q", x.Old.File, x.Old.Func, x.Old.Reason, x.Old.Source)
	if x.New.Reason != x.Old.Reason {
		s += " now " + x.New.Reason
	} else {
		s += fmt.Sprintf(" now reads %q", x.New.Source)
	}
	if x.MovesTo != "" {
		s += " and moves to " + x.MovesTo
	}
	return s
}

// Clean reports whether the lists hold exactly what Check found.
func (d *Drift) Clean() bool {
	for _, b := range d.Baselines {
		if len(b.Added) > 0 || len(b.Stale) > 0 || slices.ContainsFunc(b.Restated, func(x Restatement) bool { return x.MovesTo != "" }) {
			return false
		}
	}
	return len(d.Moves) == 0 && len(d.Unlisted) == 0 && len(d.Gone) == 0 && len(d.Unkinded) == 0 && len(d.Empty) == 0 &&
		len(d.Replaceable) == 0 && len(d.ReplaceableExemptions) == 0
}

// Lines are the findings of group's roots, a line for each reason.
func (r *Ratchet) Lines(res *Result, group string) []Line {
	var out []Line
	for _, f := range res.Findings {
		if f.Group != group {
			continue
		}
		fn := f.Func
		if r.Name != nil {
			fn = r.Name(fn)
		}
		for _, reason := range f.Reasons {
			l := Line{File: f.File, Func: fn, Reason: reason, Source: f.Source, Number: f.Line, Use: r.use(reason)}
			if r.Owner != nil {
				l.Owner = r.Owner(f.File)
			}
			out = append(out, l)
		}
	}
	return out
}

// Compare reads the lists and returns how res differs from them.
func (r *Ratchet) Compare(res *Result) (*Drift, error) {
	if err := r.parseEquivalents(); err != nil {
		return nil, err
	}
	d := &Drift{Baselines: make([]BaselineDrift, len(r.Baselines))}
	added, stale := make([][]Line, len(r.Baselines)), make([][]Line, len(r.Baselines))
	for i, b := range r.Baselines {
		listed, err := r.readBaseline(b.File)
		if err != nil {
			return nil, err
		}
		d.Baselines[i] = BaselineDrift{File: b.File, Listed: listed}
		found := r.Lines(res, b.Group)
		added[i], stale[i] = diffLines(found, listed)
		if r.RequireEquivalents {
			for _, l := range found {
				if l.Use != "" {
					d.Replaceable = append(d.Replaceable, l)
				}
			}
		}
	}
	d.Moves = moves(added, stale)
	for _, p := range restated(added, stale) {
		x := Restatement{File: d.Baselines[p.from].File, Old: p.old, New: p.new}
		if p.to != p.from {
			x.MovesTo = d.Baselines[p.to].File
		}
		d.Baselines[p.from].Restated = append(d.Baselines[p.from].Restated, x)
	}
	for i := range d.Baselines {
		d.Baselines[i].Added, d.Baselines[i].Stale = added[i], stale[i]
	}

	var keys []string
	for _, e := range res.Exemptions {
		keys = append(keys, e.Entry())
		if kind, _, ok := strings.Cut(e.Reason, ":"); r.Kinds != nil && (!ok || !slices.Contains(r.Kinds, kind)) {
			d.Unkinded = append(d.Unkinded, e)
		}
		if e.Reached && len(e.Covers) == 0 && !e.InSource {
			d.Empty = append(d.Empty, e)
		}
		if r.RequireEquivalents && slices.ContainsFunc(e.Covers, func(c string) bool {
			i := strings.Index(c, ": calls ")
			return i >= 0 && r.use(c[i+2:]) != ""
		}) {
			d.ReplaceableExemptions = append(d.ReplaceableExemptions, e)
		}
	}
	if r.Exemptions == "" {
		return d, nil
	}
	b, err := os.ReadFile(r.Exemptions)
	if err != nil {
		return nil, err
	}
	// An entry is a line and the indented lines under it.
	var listed []string
	for _, l := range strings.Split(string(b), "\n") {
		switch {
		case l == "" || strings.HasPrefix(l, "#"):
		case strings.HasPrefix(l, "\t") && len(listed) > 0:
			listed[len(listed)-1] += "\n" + l
		default:
			listed = append(listed, l)
		}
	}
	slices.Sort(keys)
	for _, k := range keys {
		if i := slices.Index(listed, k); i >= 0 {
			listed = slices.Delete(listed, i, i+1)
		} else {
			d.Unlisted = append(d.Unlisted, k)
		}
	}
	d.Gone = listed
	return d, nil
}

// Prune rewrites each baseline without its stale lines and with its moves
// applied. It refuses while anything was added, which says the tree is
// mid-change rather than fixed.
func (r *Ratchet) Prune(d *Drift) error {
	for _, b := range d.Baselines {
		if len(b.Added) > 0 {
			return errors.New("an allocation is in no baseline, so the tree is mid-change or unfixed")
		}
	}
	for i, b := range d.Baselines {
		kept, _ := diffLines(b.Listed, b.Stale)
		for _, m := range d.Moves {
			if m.From == i {
				kept, _ = diffLines(kept, []Line{m.Line})
			}
			if m.To == i {
				kept = append(kept, m.Line)
			}
		}
		if err := r.writeBaseline(b.File, kept); err != nil {
			return err
		}
	}
	return nil
}

// Restate rewrites each baseline with the new text of its Restated lines,
// moving one whose MovesTo names another baseline there with its owner, and
// returns them. A pairing is a guess, so what it pairs needs review.
func (r *Ratchet) Restate(d *Drift) ([]Restatement, error) {
	var out []Restatement
	kept := make([][]Line, len(d.Baselines))
	for i, b := range d.Baselines {
		kept[i] = slices.Clone(b.Listed)
	}
	for i := range d.Baselines {
		b := &d.Baselines[i]
		for _, p := range b.Restated {
			out = append(out, p)
			j := slices.IndexFunc(kept[i], func(l Line) bool { return l.Key() == p.Old.Key() })
			l := kept[i][j]
			l.Reason, l.Source = p.New.Reason, p.New.Source
			if p.MovesTo == "" {
				kept[i][j] = l
				continue
			}
			kept[i] = slices.Delete(kept[i], j, j+1)
			to := slices.IndexFunc(d.Baselines, func(b BaselineDrift) bool { return b.File == p.MovesTo })
			kept[to] = append(kept[to], l)
		}
		b.Restated = nil
	}
	for i := range d.Baselines {
		if err := r.writeBaseline(d.Baselines[i].File, kept[i]); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// WriteExemptions rewrites the exemptions list from res, each exemption with
// what it covers.
func (r *Ratchet) WriteExemptions(res *Result) error {
	var keys []string
	for _, e := range res.Exemptions {
		keys = append(keys, e.Entry())
	}
	slices.Sort(keys)
	body := r.ExemptionsHeader + strings.Join(keys, "\n")
	if len(keys) > 0 {
		body += "\n"
	}
	return os.WriteFile(r.Exemptions, []byte(body), 0o644)
}

func (r *Ratchet) readBaseline(path string) ([]Line, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	fields, want := 4, "file | function | reason | source"
	if r.Owner != nil {
		fields, want = 5, "owner | "+want
	}
	var out []Line
	for i, l := range strings.Split(string(b), "\n") {
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		f := strings.SplitN(l, " | ", fields)
		if len(f) != fields {
			return nil, fmt.Errorf("%s:%d: want %s, got %q", path, i+1, want, l)
		}
		if r.Owner == nil {
			f = append([]string{""}, f...)
		}
		out = append(out, Line{Owner: f[0], File: f[1], Func: f[2], Reason: f[3], Source: f[4], Use: r.use(f[3])})
	}
	return out, nil
}

func (r *Ratchet) writeBaseline(path string, lines []Line) error {
	lines = slices.Clone(lines)
	slices.SortFunc(lines, func(a, b Line) int {
		return cmp.Or(cmp.Compare(a.Owner, b.Owner), cmp.Compare(a.File, b.File), cmp.Compare(a.Func, b.Func),
			cmp.Compare(a.Reason, b.Reason), cmp.Compare(a.Source, b.Source))
	})
	var b strings.Builder
	b.WriteString(r.Header)
	for _, l := range lines {
		b.WriteString(l.String() + "\n")
	}
	return os.WriteFile(path, []byte(b.String()), 0o644)
}

// diffLines returns the found lines the baseline doesn't hold and the
// baseline's lines nothing found matches, counting repeats.
func diffLines(found, base []Line) (added, stale []Line) {
	left := map[string]int{}
	for _, l := range base {
		left[l.Key()]++
	}
	for _, l := range found {
		if left[l.Key()] > 0 {
			left[l.Key()]--
		} else {
			added = append(added, l)
		}
	}
	for _, l := range base {
		if left[l.Key()] > 0 {
			left[l.Key()]--
			stale = append(stale, l)
		}
	}
	return added, stale
}

// moves takes out of each baseline's added and stale lines the ones that are
// one line changing baseline, keeping its owner, and returns them.
func moves(added, stale [][]Line) []Move {
	var out []Move
	for to := range added {
		var still []Line
		for _, l := range added[to] {
			moved := false
			for from := range stale {
				if from == to {
					continue
				}
				if j := slices.IndexFunc(stale[from], func(s Line) bool { return s.Key() == l.Key() }); j >= 0 {
					l.Owner = stale[from][j].Owner
					stale[from] = slices.Delete(stale[from], j, j+1)
					out = append(out, Move{l, from, to})
					moved = true
					break
				}
			}
			if !moved {
				still = append(still, l)
			}
		}
		added[to] = still
	}
	return out
}

// restatedPair is a stale line of baseline from paired with a new line of
// baseline to.
type restatedPair struct {
	old, new Line
	from, to int
}

// restated pairs new lines with stale lines that are the same allocation
// restated: one of the same function and reason whose statement's text
// changed, or one of the same function and statement whose escape names
// another predeclared type. added and stale hold each baseline's lines. It
// pairs as many lines as can be paired, whatever their order or baseline;
// among those pairings it takes the fewest across baselines, then the most
// that keep their statement, then the nearest to listing order, so reworded
// lines pair first with first. It takes the pairs out of added and stale and
// returns them.
func restated(added, stale [][]Line) []restatedPair {
	type at struct {
		l    Line
		b    int
		rank int // its place among the lines of its baseline, function, and reason
	}
	ranked := func(lines [][]Line) []at {
		var out []at
		seen := map[[2]string]int{}
		for b := range lines {
			for _, l := range lines[b] {
				k := [2]string{fmt.Sprint(b, " ", l.File, " ", l.Func), l.Reason}
				out = append(out, at{l, b, seen[k]})
				seen[k]++
			}
		}
		return out
	}
	news, olds := ranked(added), ranked(stale)
	owner := make([]int, len(olds)) // the new line stale line j is paired with, or -1
	for j := range owner {
		owner[j] = -1
	}
	// Lines pair only within one file and function, so each is assigned on
	// its own.
	var funcs []string
	byFunc := map[string][2][]int{}
	for i, n := range news {
		k := n.l.File + " | " + n.l.Func
		if _, ok := byFunc[k]; !ok {
			funcs = append(funcs, k)
		}
		f := byFunc[k]
		f[0] = append(f[0], i)
		byFunc[k] = f
	}
	for j, o := range olds {
		k := o.l.File + " | " + o.l.Func
		if f, ok := byFunc[k]; ok {
			f[1] = append(f[1], j)
			byFunc[k] = f
		}
	}
	for _, k := range funcs {
		cost := func(i, j int) (pairCost, bool) {
			pairChecks.Add(1)
			n, o := news[i], olds[j]
			if n.l.Use != "" {
				// A new statement that still calls a function with a
				// replacement uses the replacement instead.
				return pairCost{}, false
			}
			if o.l.Reason != n.l.Reason && (o.l.Source != n.l.Source || !retyped(o.l.Reason, n.l.Reason)) {
				return pairCost{}, false
			}
			var x pairCost
			if o.b != n.b {
				x[1] = 1
			}
			if o.l.Source != n.l.Source {
				x[2] = 1
			}
			d := int64(n.rank - o.rank)
			x[3] = d * d
			return x, true
		}
		// Only lines that something on the other side can take go into the
		// assignment, with the smaller side as its rows, so its work grows with
		// the lines that can pair rather than with every line found.
		var newSide, oldSide []int
		taken := make([]bool, len(byFunc[k][1]))
		for _, i := range byFunc[k][0] {
			fits := false
			for c, j := range byFunc[k][1] {
				if _, ok := cost(i, j); ok {
					fits, taken[c] = true, true
				}
			}
			if fits {
				newSide = append(newSide, i)
			}
		}
		for c, j := range byFunc[k][1] {
			if taken[c] {
				oldSide = append(oldSide, j)
			}
		}
		rows, cols, flip := newSide, oldSide, false
		if len(oldSide) < len(newSide) {
			rows, cols, flip = oldSide, newSide, true
		}
		cell := func(r, c int) (pairCost, bool) {
			if c >= len(cols) {
				return pairCost{1, 0, 0, 0}, true
			}
			if flip {
				return cost(cols[c], rows[r])
			}
			return cost(rows[r], cols[c])
		}
		for r, c := range assign(len(rows), len(cols)+len(rows), cell) {
			switch {
			case c >= len(cols):
			case flip:
				owner[rows[r]] = cols[c]
			default:
				owner[cols[c]] = rows[r]
			}
		}
	}
	paired := make([]bool, len(news))
	var pairs []restatedPair
	for b := range stale {
		stale[b], added[b] = nil, nil
	}
	for j, s := range olds {
		if owner[j] < 0 {
			stale[s.b] = append(stale[s.b], s.l)
			continue
		}
		paired[owner[j]] = true
		n := news[owner[j]]
		pairs = append(pairs, restatedPair{s.l, n.l, s.b, n.b})
	}
	for i, n := range news {
		if !paired[i] {
			added[n.b] = append(added[n.b], n.l)
		}
	}
	return pairs
}

// pairChecks counts the pairs restated weighs, so tests can bound its work.
var pairChecks atomic.Int64

// pairCost is what one pairing costs, compared in order: a line left
// unpaired, a pair across baselines, a pair whose statement changed, and the
// square of how far apart the two lines are listed.
type pairCost [4]int64

func (x pairCost) plus(y pairCost) pairCost {
	for i := range x {
		x[i] += y[i]
	}
	return x
}

func (x pairCost) minus(y pairCost) pairCost {
	for i := range x {
		x[i] -= y[i]
	}
	return x
}

func (x pairCost) less(y pairCost) bool { return slices.Compare(x[:], y[:]) < 0 }

// assign gives each of rows rows a distinct column of cols, rows <= cols, at
// the least total cost, by the Hungarian method. cost reports a cell's cost
// and whether the row may take that column; every row must be able to take
// enough columns that an assignment exists. It returns each row's column.
func assign(rows, cols int, cost func(r, c int) (pairCost, bool)) []int {
	u, v := make([]pairCost, rows+1), make([]pairCost, cols+1)
	p, way := make([]int, cols+1), make([]int, cols+1) // p[c] is the row (from 1) holding column c (from 1)
	minv, set, used := make([]pairCost, cols+1), make([]bool, cols+1), make([]bool, cols+1)
	for i := 1; i <= rows; i++ {
		p[0] = i
		j0 := 0
		clear(set)
		clear(used)
		for {
			used[j0] = true
			i0, j1 := p[j0], 0
			var delta pairCost
			for j := 1; j <= cols; j++ {
				if used[j] {
					continue
				}
				if c, ok := cost(i0-1, j-1); ok {
					if cur := c.minus(u[i0]).minus(v[j]); !set[j] || cur.less(minv[j]) {
						minv[j], set[j], way[j] = cur, true, j0
					}
				}
				if set[j] && (j1 == 0 || minv[j].less(delta)) {
					delta, j1 = minv[j], j
				}
			}
			for j := 0; j <= cols; j++ {
				if used[j] {
					u[p[j]] = u[p[j]].plus(delta)
					v[j] = v[j].minus(delta)
				} else if set[j] {
					minv[j] = minv[j].minus(delta)
				}
			}
			j0 = j1
			if p[j0] == 0 {
				break
			}
		}
		for j0 != 0 {
			j1 := way[j0]
			p[j0] = p[j1]
			j0 = j1
		}
	}
	out := make([]int, rows)
	for j := 1; j <= cols; j++ {
		if p[j] != 0 {
			out[p[j]-1] = j - 1
		}
	}
	return out
}

// predeclaredTypes are the type names Go declares itself.
var predeclaredTypes = []string{"any", "bool", "byte", "complex64", "complex128", "error", "float32", "float64",
	"int", "int8", "int16", "int32", "int64", "rune", "string", "uint", "uint8", "uint16", "uint32", "uint64", "uintptr"}

// retyped reports whether a and b are escape reasons that differ only in
// predeclared type names, each where a type goes: after '[', ']', or '*', or after
// a name, as a struct field's type follows its name. A name anywhere else, or
// inside a quoted tag, has to match.
func retyped(a, b string) bool {
	if a == b || !strings.HasPrefix(a, "escapes: ") || !strings.HasPrefix(b, "escapes: ") {
		return false
	}
	ta, tb := reasonTokens(a), reasonTokens(b)
	if len(ta) != len(tb) {
		return false
	}
	quoted, prev := false, ""
	for i, x := range ta {
		if x != tb[i] {
			typePlace := prev == "[" || prev == "]" || prev == "*" || wordToken(prev)
			if quoted || !typePlace || !slices.Contains(predeclaredTypes, x) || !slices.Contains(predeclaredTypes, tb[i]) {
				return false
			}
		}
		if x == `"` && prev != `\` {
			quoted = !quoted
		}
		if x != " " {
			prev = x
		}
	}
	return true
}

// wordToken reports whether t is a word of reasonTokens.
func wordToken(t string) bool {
	r, _ := utf8.DecodeRuneInString(t)
	return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r)
}

// reasonTokens splits s into words of letters, digits, '_', and '.', and
// every other character on its own.
func reasonTokens(s string) []string {
	var out []string
	word := func(r rune) bool { return r == '_' || r == '.' || unicode.IsLetter(r) || unicode.IsDigit(r) }
	inWord := false
	for _, r := range s {
		if word(r) && inWord {
			out[len(out)-1] += string(r)
		} else {
			out = append(out, string(r))
		}
		inWord = word(r)
	}
	return out
}
