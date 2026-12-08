package noalloc

import (
	"cmp"
	"flag"
	"fmt"
	"os"
	"slices"
	"strings"
)

// RatchetRun is what one run of a Ratchet may change in its lists. A test
// that holds a tree to a Ratchet registers it as flags with Register and
// passes it to Run.
type RatchetRun struct {
	// Update rewrites the exemptions list from the tree.
	Update bool
	// Prune drops the baseline lines that no longer allocate and applies
	// moves between baselines.
	Prune bool
	// Restate gives a listed line the new text of its statement, pairing a
	// new and a stale line of one function with the same reason.
	Restate bool
	// Add lists each allocation no baseline lists, leaving every listed line
	// as it is.
	Add bool
	// Tidy prunes and rewrites the exemptions when nothing fails, which is
	// safe to run unattended: every list it writes holds a subset of the
	// lines it read.
	Tidy bool
	// Files, when set, limits every change above to the lines and exemptions
	// of the files it accepts, so one change can update its own lines while
	// other unfinished work in the tree leaves the lists as they are. What
	// fails is judged across the whole tree either way.
	Files func(file string) bool
}

// Register adds the run's flags to fs: -update, -prune, -restate, -add, and
// -only, a comma-separated list of files, or of directories ending in "/",
// that sets Files.
func (run *RatchetRun) Register(fs *flag.FlagSet) {
	fs.BoolVar(&run.Update, "update", false, "rewrite the exemptions list from the //noalloc:exempt comments in the tree")
	fs.BoolVar(&run.Prune, "prune", false, "drop the baseline lines that no longer allocate")
	fs.BoolVar(&run.Restate, "restate", false, "give a baseline line the new text of its statement, pairing a new and a stale line "+
		"of one function with the same reason; review what it pairs")
	fs.BoolVar(&run.Add, "add", false, "add a baseline line for each allocation no line lists, leaving every listed line as it is; "+
		"review what it adds")
	fs.Func("only", "limit -update, -prune, -restate, and -add to these comma-separated files, or directories ending in /", func(s string) error {
		run.Files = FileSet(strings.Split(s, ","))
		return nil
	})
}

// FileSet accepts each file it lists and every file under a directory it
// lists ending in "/", as the lists name files.
func FileSet(paths []string) func(file string) bool {
	return func(file string) bool {
		for _, p := range paths {
			if p = strings.TrimSpace(p); p != "" && (file == p || strings.HasSuffix(p, "/") && strings.HasPrefix(file, p)) {
				return true
			}
		}
		return false
	}
}

// RatchetOutcome is what Run found and did: Failures a person has to review,
// Notes drift Tidy or Prune can write away, and Changes each line a flag
// wrote.
type RatchetOutcome struct {
	Failures, Notes, Changes []string
}

// Run makes the changes run asks for to r's lists, then judges what still
// differs from res.
func (r *Ratchet) Run(res *Result, run RatchetRun) (*RatchetOutcome, error) {
	out := &RatchetOutcome{}
	scope := func(d *Drift) *Drift {
		if run.Files == nil {
			return d
		}
		return d.Only(run.Files)
	}
	if run.Update {
		if err := r.writeExemptionsIn(res, run.Files); err != nil {
			return nil, err
		}
	}
	d, err := r.Compare(res)
	if err != nil {
		return nil, err
	}
	if run.Restate {
		restated, err := r.Restate(scope(d))
		if err != nil {
			return nil, err
		}
		for _, x := range restated {
			out.Changes = append(out.Changes, fmt.Sprintf("%s: restated %s", x.File, x))
		}
		if d, err = r.Compare(res); err != nil {
			return nil, err
		}
	}
	if run.Add {
		added, err := r.AddLines(scope(d))
		if err != nil {
			return nil, err
		}
		for _, l := range added {
			out.Changes = append(out.Changes, "added: "+l.String())
		}
		if d, err = r.Compare(res); err != nil {
			return nil, err
		}
	}
	if run.Prune {
		if err := r.Prune(scope(d)); err != nil {
			return nil, fmt.Errorf("-prune left the baselines alone: %w", err)
		}
		if d, err = r.Compare(res); err != nil {
			return nil, err
		}
	}
	out.Failures, out.Notes = r.Judge(d)
	if run.Tidy && len(out.Failures) == 0 {
		if err := r.Prune(scope(d)); err != nil {
			return nil, fmt.Errorf("tidy: %w", err)
		}
		if err := r.writeExemptionsIn(res, run.Files); err != nil {
			return nil, fmt.Errorf("tidy: %w", err)
		}
	}
	return out, nil
}

// Only is d limited to the lines and exemptions of the files in accepts.
// Each baseline keeps all it lists.
func (d *Drift) Only(in func(file string) bool) *Drift {
	lines := func(ls []Line) []Line {
		return slices.DeleteFunc(slices.Clone(ls), func(l Line) bool { return !in(l.File) })
	}
	exemptions := func(es []Exemption) []Exemption {
		return slices.DeleteFunc(slices.Clone(es), func(e Exemption) bool { return !in(e.File) })
	}
	entries := func(es []string) []string {
		return slices.DeleteFunc(slices.Clone(es), func(e string) bool { return !in(entryFile(e)) })
	}
	o := &Drift{
		Moves:                 slices.DeleteFunc(slices.Clone(d.Moves), func(m Move) bool { return !in(m.Line.File) }),
		Unlisted:              entries(d.Unlisted),
		Gone:                  entries(d.Gone),
		Unkinded:              exemptions(d.Unkinded),
		Empty:                 exemptions(d.Empty),
		Replaceable:           lines(d.Replaceable),
		ReplaceableExemptions: exemptions(d.ReplaceableExemptions),
	}
	for _, b := range d.Baselines {
		o.Baselines = append(o.Baselines, BaselineDrift{
			File:     b.File,
			Listed:   b.Listed,
			Added:    lines(b.Added),
			Stale:    lines(b.Stale),
			Restated: slices.DeleteFunc(slices.Clone(b.Restated), func(x Restatement) bool { return !in(x.Old.File) }),
		})
	}
	return o
}

// entryFile is the file an exemptions list entry names, before its first
// ": ", as Exemption.Entry writes it.
func entryFile(entry string) string {
	file, _, _ := strings.Cut(entry, ": ")
	return file
}

// writeExemptionsIn rewrites the exemptions list from res for the files in
// accepts, keeping every entry of the other files as the list has it. A nil
// in rewrites the whole list.
func (r *Ratchet) writeExemptionsIn(res *Result, in func(file string) bool) error {
	if in == nil {
		return r.WriteExemptions(res)
	}
	body, err := os.ReadFile(r.Exemptions)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	var keys []string
	for _, e := range listEntries(string(body)) {
		if !in(entryFile(e)) {
			keys = append(keys, e)
		}
	}
	for _, e := range res.Exemptions {
		if in(e.File) {
			keys = append(keys, e.Entry())
		}
	}
	slices.Sort(keys)
	out := r.ExemptionsHeader + strings.Join(keys, "\n")
	if len(keys) > 0 {
		out += "\n"
	}
	return os.WriteFile(r.Exemptions, []byte(out), 0o644)
}

// listEntries are the entries of an exemptions list, each with the indented
// lines under it, as Exemption.Entry writes them.
func listEntries(list string) []string {
	var out []string
	for _, l := range strings.Split(list, "\n") {
		switch {
		case l == "" || strings.HasPrefix(l, "#"):
		case strings.HasPrefix(l, "\t") && len(out) > 0:
			out[len(out)-1] += "\n" + l
		default:
			out = append(out, l)
		}
	}
	return out
}

// Judge sorts d into failures and notes. A failure is anything a person has
// to review: an added line, a restated one (Compare pairs a new line with a
// stale one of the same function and reason, which may be a new allocation
// beside a fixed one), a call Equivalents names a replacement for, and an
// exemption that is new, covers more, or names no allowed kind. A note is
// drift Tidy can write away by deleting: a stale line, a line that moved
// between baselines, a gone or shrunk exemption, and an exemption that
// exempts nothing.
func (r *Ratchet) Judge(d *Drift) (failures, notes []string) {
	for _, b := range d.Baselines {
		for _, l := range b.Added {
			if l.Use != "" {
				failures = append(failures, fmt.Sprintf("%s:%d: %s: %s (%s): a new allocation a root reaches; use %s instead, which -add will not list",
					l.File, l.Number, l.Func, l.Reason, l.Owner, l.Use))
				continue
			}
			failures = append(failures, fmt.Sprintf("%s:%d: %s: %s (%s): a new allocation a root reaches; its line would be: %s",
				l.File, l.Number, l.Func, l.Reason, l.Owner, l))
		}
		for _, rs := range b.Restated {
			failures = append(failures, fmt.Sprintf("%s lists %s; after review, -restate updates it", b.File, rs))
		}
		for _, l := range b.Stale {
			notes = append(notes, fmt.Sprintf("%s no longer allocates: %s; -prune deletes its line", b.File, l))
		}
	}
	for _, l := range d.Replaceable {
		failures = append(failures, fmt.Sprintf("%s:%d: %s: %s: use %s instead", l.File, l.Number, l.Func, l.Reason, l.Use))
	}
	for _, e := range d.ReplaceableExemptions {
		failures = append(failures, fmt.Sprintf("%s:%d: //noalloc:exempt %s: covers a call Equivalents names a replacement for; call it instead",
			e.File, e.Line, e.Reason))
	}
	for _, m := range d.Moves {
		notes = append(notes, fmt.Sprintf("%s moved from %s to %s, as another group's roots reach it first now or no longer do; -prune moves it",
			m.Line, d.Baselines[m.From].File, d.Baselines[m.To].File))
	}
	for _, e := range d.Unkinded {
		failures = append(failures, fmt.Sprintf("%s:%d: //noalloc:exempt %s: the reason must start with one of %q and a colon",
			e.File, e.Line, e.Reason, r.Kinds))
	}
	for _, e := range d.Empty {
		notes = append(notes, fmt.Sprintf("%s:%d: //noalloc:exempt %s: exempts nothing; its line and what it calls allocate nothing, so delete it",
			e.File, e.Line, e.Reason))
	}
	shrunk := shrunkExemptions(d)
	for _, k := range d.Unlisted {
		if shrunk[k] {
			notes = append(notes, fmt.Sprintf("%s lists this exemption covering more than it does now: %s", r.Exemptions, k))
			continue
		}
		failures = append(failures, fmt.Sprintf("exemption not in %s: %s; after review, -update lists it", r.Exemptions, k))
	}
	for _, k := range d.Gone {
		if !shrunk[k] {
			notes = append(notes, fmt.Sprintf("%s lists an exemption the tree no longer has: %s", r.Exemptions, k))
		}
	}
	return failures, notes
}

// shrunkExemptions are the entries of d.Unlisted and d.Gone that are one
// exemption covering fewer allocations than its listed entry: the same first
// line, and each line it covers now listed under it at least as many times.
func shrunkExemptions(d *Drift) map[string]bool {
	shrunk := map[string]bool{}
	for _, now := range d.Unlisted {
		head, covers, _ := strings.Cut(now, "\n")
		for _, listed := range d.Gone {
			listedHead, listedCovers, _ := strings.Cut(listed, "\n")
			if head != listedHead || shrunk[listed] {
				continue
			}
			left := map[string]int{}
			for _, l := range strings.Split(listedCovers, "\n") {
				left[l]++
			}
			within := true
			if covers != "" {
				for _, l := range strings.Split(covers, "\n") {
					if left[l] == 0 {
						within = false
						break
					}
					left[l]--
				}
			}
			if within {
				shrunk[now], shrunk[listed] = true, true
				break
			}
		}
	}
	return shrunk
}

// AddLines writes each baseline's Added lines into its file, each before the
// first listed line that sorts after it, and returns them. A line that calls a
// function Equivalents names a replacement for is never added: the code calls
// the replacement instead. Every other byte of the file stays as it was, and
// a file with nothing to add is not written.
func (r *Ratchet) AddLines(d *Drift) ([]Line, error) {
	var out []Line
	for _, b := range d.Baselines {
		if len(b.Added) == 0 {
			continue
		}
		body, err := os.ReadFile(b.File)
		if err != nil {
			return nil, err
		}
		rows := strings.SplitAfter(string(body), "\n")
		if rows[len(rows)-1] == "" {
			rows = rows[:len(rows)-1]
		}
		if n := len(rows); n > 0 && !strings.HasSuffix(rows[n-1], "\n") {
			rows[n-1] += "\n"
		}
		// listed[k] is the row Listed[k] was read from, as readBaseline skips
		// blank and comment rows.
		var listed []int
		for i, row := range rows {
			if row != "\n" && !strings.HasPrefix(row, "#") {
				listed = append(listed, i)
			}
		}
		if len(listed) != len(b.Listed) {
			return nil, fmt.Errorf("%s: %d lines read, %d listed", b.File, len(listed), len(b.Listed))
		}
		before := map[int][]Line{}
		for _, l := range b.Added {
			if l.Use != "" {
				continue
			}
			k, _ := slices.BinarySearchFunc(b.Listed, l, compareLines)
			at := len(rows)
			if k < len(listed) {
				at = listed[k]
			}
			before[at] = append(before[at], l)
			out = append(out, l)
		}
		if len(before) == 0 {
			continue
		}
		var w strings.Builder
		for i := 0; i <= len(rows); i++ {
			slices.SortFunc(before[i], compareLines)
			for _, l := range before[i] {
				w.WriteString(l.String() + "\n")
			}
			if i < len(rows) {
				w.WriteString(rows[i])
			}
		}
		if err := os.WriteFile(b.File, []byte(w.String()), 0o644); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// compareLines orders lines as a baseline lists them.
func compareLines(a, b Line) int {
	return cmp.Or(cmp.Compare(a.Owner, b.Owner), cmp.Compare(a.File, b.File), cmp.Compare(a.Func, b.Func),
		cmp.Compare(a.Reason, b.Reason), cmp.Compare(a.Source, b.Source))
}
