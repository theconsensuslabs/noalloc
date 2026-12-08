package alloctest

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"path/filepath"
	"reflect"
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"runtime/pprof"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// pkgPrefix is how every function in this package is named in a stack.
const pkgPrefix = "github.com/theconsensuslabs/noalloc/alloctest."

// bookkeepingFrames are the functions that allocate the runtime's own
// bookkeeping: an OS thread's, a goroutine's, a blocked goroutine's wait
// record, a deferred call's record, and a sync.Pool's array of per-processor
// caches. Measured code can reach them, but each is allocated only when a free
// list is empty or after a collection, which depends on what else the process
// did, and the pool's array is sized by GOMAXPROCS. They are never counted.
var bookkeepingFrames = []string{
	"runtime.allocm", "runtime.newm", "runtime.mcommoninit",
	"runtime.malg",
	"runtime.acquireSudog",
	"runtime.newdefer",
	"sync.(*Pool).pinSlow",
}

// ownFrames are this package's functions that allocate for a measurement's own
// bookkeeping, such as its snapshots of the profile.
var ownFrames = []string{
	pkgPrefix + "NewSeries", pkgPrefix + "newSeries",
	pkgPrefix + "(*Series).Measure", pkgPrefix + "fillTinyBlock",
	pkgPrefix + "funcNames",
}

// Count is what a measurement charged to the measured code: the bytes and heap
// objects it allocated, and the call stacks they came from.
//
// Outside -race, the runtime packs pointer-free objects under 16 bytes into
// shared 16-byte blocks, and the profile records only the allocation that
// opens a block. Such objects are charged per block, 16 bytes and one object
// each, so two 8-byte objects count as one. A measurement opens a fresh block
// before the call, so a call that makes one counts at least one. A call whose
// only allocations fit in a block another goroutine opened on the same
// processor during the call counts zero.
type Count struct {
	Bytes, Objects uint64
	// Stacks holds one entry per call stack that allocated, sorted by bytes,
	// largest first.
	Stacks []Stack
}

// Stack is what one call stack allocated within a measurement.
type Stack struct {
	// Frames names each function from the allocation up to the measured code,
	// with its file and line, one per line.
	Frames         string
	Bytes, Objects uint64
}

// Measure is what one call of fn allocates on its own goroutine, and on any
// goroutine running inside one of workers, functions such as a worker pool's
// loop that do work for the caller. Allocations by other goroutines, and the
// runtime's own bookkeeping (see bookkeepingFrames), are not counted. To measure a
// stretch of several calls, pass a closure that makes them.
//
// It collects garbage once before fn and once after, and none while fn runs,
// so it costs at least a millisecond a call, and more on a large heap. A
// collection moves what every sync.Pool holds to the pool's victim cache, where
// a Get on the processor that Put it still finds it; a second empties it. To
// measure calls one after another that draw on pools the earlier calls filled,
// use a Series. The call runs on one processor (GOMAXPROCS 1), so every
// call finds what the one before it put in a pool's per-processor cache.
// Measurements must not overlap: one started while another runs fails t.
func Measure(t testing.TB, fn func(), workers ...any) Count {
	t.Helper()
	s := newSeries(t, workers)
	defer s.Stop()
	return s.Measure(fn)
}

// Series measures calls one after another, as Measure does each, with one
// collection between each call and the next, so what a call puts in a
// sync.Pool is in the pool's victim cache for the next. Apart from those,
// collection runs only inside a call that allocates more than seriesHeadroom,
// so garbage the test makes between calls is freed at the end of the next
// call. workers must be idle between calls: what they allocate then is
// charged to the next call.
type Series struct {
	t           testing.TB
	m           measurement
	last, spare snapshot
	rate, gc    int
	procs       int
	limit       int64
	stopped     bool
}

// NewSeries starts a series of measurements. Stop must be called before another
// measurement starts; the end of t calls it if nothing has.
func NewSeries(t testing.TB, workers ...any) *Series {
	t.Helper()
	s := newSeries(t, workers)
	t.Cleanup(s.Stop)
	return s
}

func newSeries(t testing.TB, workers []any) *Series {
	t.Helper()
	if active.Add(1) != 1 {
		active.Add(-1)
		t.Fatal("alloctest: a measurement started while another was running; tests that measure allocation must not run in parallel")
	}
	s := &Series{t: t, m: measurement{target: pkgPrefix + "call", workers: funcNames(t, workers)}}
	s.rate = runtime.MemProfileRate
	s.procs = runtime.GOMAXPROCS(0)
	// runtime.GC returns only after a cycle that began after it was called,
	// and publishes that cycle to the profile, so everything allocated before
	// it is in the profile after it. Without it, what a worker allocated since
	// the last collection would be charged to the first call.
	runtime.GC()
	// Only the series' own collections run, unless a call allocates more than
	// seriesHeadroom: reading the profile allocates enough to start a cycle,
	// which would empty the pools the calls draw from.
	s.gc = debug.SetGCPercent(-1)
	s.limit = debug.SetMemoryLimit(-1)
	var ok bool
	s.last, ok = s.m.read(profile.reads[0])
	s.spare = profile.reads[1]
	allowHeadroom()
	if !ok {
		s.Stop()
		t.Fatal(collectedWhileReading)
	}
	return s
}

// collectedWhileReading is how a measurement fails when collections that
// other goroutines started kept changing the profile between its two reads.
const collectedWhileReading = "alloctest: collections another goroutine started kept changing the profile while the measurement read it; stop the goroutines that call runtime.GC before measuring"

// Measure is what one call of fn allocates, counted as the package-level
// Measure counts it.
func (s *Series) Measure(fn func()) Count {
	s.t.Helper()
	if s.stopped {
		s.t.Fatal("alloctest: a measurement on a stopped Series")
	}
	// Only the call runs on one processor and records every allocation, so the
	// test around it and the collections between calls run at full speed.
	// sync.Pool and the tiny allocator keep per-processor state, and the
	// collection between calls leaves a pool's values where only their own
	// processor finds them, so on several processors a call's count would
	// depend on which one it ran on. A rate of 1 records every allocation
	// from the first, whatever the sampling state the processor held.
	runtime.GOMAXPROCS(1)
	runtime.MemProfileRate = 1
	fillTinyBlock()
	call(fn)
	runtime.MemProfileRate = s.rate
	runtime.GOMAXPROCS(s.procs)
	runtime.GC()
	after := shortSnapshot(s.spare)
	c, deep, readText := s.m.charge(s.last, after)
	ok := true
	if readText {
		after, ok = s.m.read(after)
	}
	s.spare, s.last = s.last, after
	allowHeadroom()
	if !ok {
		s.t.Fatal(collectedWhileReading)
	}
	if len(deep) > 0 {
		s.t.Fatalf("alloctest: %d stack(s) that allocated during the measurement were deeper than the profile's %d frames, so whether the measured code made them is unknown:\n\n%s",
			len(deep), profileDepth, strings.Join(deep, "\n\n"))
	}
	return c
}

// Stop ends the series, restoring collection.
func (s *Series) Stop() {
	if s.stopped {
		return
	}
	s.stopped = true
	profile.reads = [2]snapshot{s.last, s.spare}
	s.last, s.spare = nil, nil
	debug.SetGCPercent(s.gc)
	debug.SetMemoryLimit(s.limit)
	active.Add(-1)
}

// tinyFill holds what fillTinyBlock allocates.
var tinyFill struct {
	a *[6]byte
	b *[3]byte
	c *[9]byte
	d *[4]byte
}

// fillTinyBlock leaves the running processor's tiny block full, whatever it
// held before, so the next pointer-free allocation under 16 bytes opens a
// block of its own. The runtime packs such allocations into 16-byte blocks
// and records only the one that opens a block, so without it what a call
// is charged would depend on what the code before it allocated. These four
// sizes take every offset a block can be at to a full block.
//
//go:noinline
func fillTinyBlock() {
	tinyFill.a = new([6]byte)
	tinyFill.b = new([3]byte)
	tinyFill.c = new([9]byte)
	tinyFill.d = new([4]byte)
}

// call runs fn under a frame Measure can find in every stack fn allocates from.
//
//go:noinline
func call(fn func()) { fn() }

// Bytes is what one call of fn allocates, in bytes, as Measure counts it.
func Bytes(t testing.TB, fn func(), workers ...any) uint64 {
	t.Helper()
	return Measure(t, fn, workers...).Bytes
}

// Objects is how many heap objects one call of fn allocates, as Measure counts
// them.
func Objects(t testing.TB, fn func(), workers ...any) uint64 {
	t.Helper()
	return Measure(t, fn, workers...).Objects
}

// active is how many measurements are running. Two at once would each charge
// what the other's workers allocate.
var active atomic.Int32

// measurement is which frames charge an allocation to the measured code.
type measurement struct {
	target  string
	workers []string
}

// tally is what one stack in the text profile counts.
type tally struct {
	stack []uintptr
	counts
}

// counts is what the records of one stack add up to.
type counts struct{ bytes, objects uint64 }

// snapshot is a read of runtime.MemProfile, summed by the number profile.ids
// gives each stack.
type snapshot []counts

// profileDepth is the most frames the runtime records for an allocation:
// GODEBUG=profstackdepth, 128 unless the binary sets it, as a test file's
// "//go:debug profstackdepth=1024" can. A stack of that many may have been
// cut. It is read when the package starts, since reading it collects
// garbage, which in a measurement's first call would empty the pools a test
// filled for it.
var profileDepth = readProfileDepth()

func readProfileDepth() int {
	defer func(rate int) { runtime.MemProfileRate = rate }(runtime.MemProfileRate)
	runtime.MemProfileRate = 1
	runtime.GC()
	depthSink = depthProbe(4096)
	runtime.GC()
	depth := 0
	for _, c := range textSnapshot() {
		// The runtime's allocator can head the stack, before depthProbe.
		frames := runtime.CallersFrames(c.stack[:min(len(c.stack), 4)])
		for f, more := frames.Next(); ; f, more = frames.Next() {
			if f.Function == pkgPrefix+"depthProbe" {
				depth = max(depth, len(c.stack))
				break
			}
			if !more {
				break
			}
		}
	}
	depthSink = nil
	if depth == 0 {
		panic("alloctest: the allocs profile has no record of depthProbe's allocation")
	}
	return depth
}

// depthSink keeps depthProbe's allocation on the heap.
var depthSink *[16]byte

// depthProbe allocates n calls deep.
//
//go:noinline
func depthProbe(n int) *[16]byte {
	if n == 0 {
		return new([16]byte)
	}
	return depthProbe(n - 1)
}

// seriesHeadroom is how much a call in a Series can allocate before a
// collection runs inside it. A collection empties pools, so a call that
// allocates more than this can find its pools empty; one that never collected
// would hold everything it allocated until it returned.
const seriesHeadroom = 256 << 20

var headroomSamples = []metrics.Sample{
	{Name: "/memory/classes/total:bytes"},
	{Name: "/memory/classes/heap/released:bytes"},
}

// allowHeadroom sets the memory limit seriesHeadroom above what the process
// holds now, which is the only thing that starts a collection while a Series
// has turned the collector's percentage off.
func allowHeadroom() {
	metrics.Read(headroomSamples)
	held := headroomSamples[0].Value.Uint64() - headroomSamples[1].Value.Uint64()
	debug.SetMemoryLimit(int64(held) + seriesHeadroom)
}

var profile struct {
	sync.Mutex
	text    bytes.Buffer
	records []runtime.MemProfileRecord
	key     []byte
	ids     []int
	// stackIDs numbers each stack runtime.MemProfile has shown, by its
	// frames, and stacks holds each by its number. The runtime never frees a
	// stack's records, so neither grows past the stacks the process has
	// allocated from.
	stackIDs map[string]int
	stacks   [][]uintptr
	// reads are the snapshots a Series reads into, kept between Series so a
	// measurement allocates only for stacks the profile had not shown before.
	reads [2]snapshot
}

// stopRecording turns the profile off until the function it returns is called,
// for reading the text profile, which allocates on every record. Only that
// read uses it: after each change of the rate, the runtime still records the
// next allocation on each processor, so which of a measurement's own
// allocations reach the profile would depend on where it ran. The rest of a
// measurement allocates only for stacks the profile had not shown before, and
// those allocations are recorded every time.
func stopRecording() func() {
	rateChanges++
	rate := runtime.MemProfileRate
	runtime.MemProfileRate = 0
	return func() { runtime.MemProfileRate = rate }
}

// shortDepth is how many frames runtime.MemProfile keeps of a stack.
const shortDepth = len(runtime.MemProfileRecord{}.Stack0)

// stackID is the number of stk's first shortDepth frames. profile is locked.
func stackID(stk []uintptr) int {
	stk = stk[:min(len(stk), shortDepth)]
	profile.key = profile.key[:0]
	for _, pc := range stk {
		profile.key = binary.LittleEndian.AppendUint64(profile.key, uint64(pc))
	}
	id, ok := profile.stackIDs[string(profile.key)]
	if !ok {
		if profile.stackIDs == nil {
			profile.stackIDs = map[string]int{}
		}
		id = len(profile.stacks)
		profile.stackIDs[string(profile.key)] = id
		profile.stacks = append(profile.stacks, slices.Clone(stk))
	}
	return id
}

// sized is into with room for every numbered stack, each at zero.
func sized(into snapshot) snapshot {
	n := len(profile.stacks)
	if cap(into) < n {
		return make(snapshot, n, n+n/4)
	}
	into = into[:n]
	clear(into)
	return into
}

// shortSnapshot reads every allocation the profile has recorded into into,
// by the first shortDepth frames of its stack. It reads runtime.MemProfile,
// which names no functions, so it costs a small part of what textSnapshot
// does.
func shortSnapshot(into snapshot) snapshot {
	profile.Lock()
	defer profile.Unlock()
	n, ok := runtime.MemProfile(profile.records, true)
	for !ok {
		profile.records = make([]runtime.MemProfileRecord, n+n/4+16)
		n, ok = runtime.MemProfile(profile.records, true)
	}
	profile.ids = profile.ids[:0]
	for i := range profile.records[:n] {
		profile.ids = append(profile.ids, stackID(profile.records[i].Stack()))
	}
	into = sized(into)
	for i, id := range profile.ids {
		r := &profile.records[i]
		into[id].bytes += uint64(r.AllocBytes)
		into[id].objects += uint64(r.AllocObjects)
	}
	return into
}

// full is the last textSnapshot a measurement read, summed by short stack as
// byShort. A record's counts only grow, so where byShort matches a short
// snapshot on every stack the short form leaves unsettled, full is what the
// text profile held for those stacks when the short snapshot was read.
var full struct {
	stacks  map[string]tally
	byShort snapshot
}

// rateChanges counts the calls of stopRecording.
var rateChanges int

// betweenReads, when set, runs between a measurement's short read of the
// profile and its read of the text profile.
var betweenReads func()

// fullReads is how many times readFull has read the text profile.
var fullReads int

// readFull reads the text profile into full.
func readFull() map[string]tally {
	fullReads++
	full.stacks = textSnapshot()
	profile.Lock()
	defer profile.Unlock()
	defer stopRecording()()
	full.byShort = sized(full.byShort)
	for _, c := range full.stacks {
		id := stackID(c.stack)
		if id >= len(full.byShort) {
			full.byShort = append(full.byShort, make(snapshot, id+1-len(full.byShort))...)
		}
		full.byShort[id].bytes += c.bytes
		full.byShort[id].objects += c.objects
	}
	return full.stacks
}

// verdicts caches whether each numbered stack is unsettled for measurements
// whose workers are workers: 0 not yet known, 1 settled, 2 unsettled.
var verdicts struct {
	workers []string
	of      []uint8
}

// unsettled reports whether stack id ends before any frame that decides how m
// charges it.
func (m *measurement) unsettled(id int) bool {
	stk := profile.stacks[id]
	if len(stk) < shortDepth {
		return false
	}
	if !slices.Equal(verdicts.workers, m.workers) {
		verdicts.workers, verdicts.of = m.workers, verdicts.of[:0]
	}
	if id >= len(verdicts.of) {
		verdicts.of = append(verdicts.of, make([]uint8, id+1-len(verdicts.of))...)
	}
	if verdicts.of[id] == 0 {
		verdicts.of[id] = 1
		if v, _ := m.classify(stk, shortDepth); v == tooDeep {
			verdicts.of[id] = 2
		}
	}
	return verdicts.of[id] == 2
}

// current reports whether full holds what the text profile held when short
// was read, for every stack short leaves unsettled.
func (m *measurement) current(short snapshot) bool {
	if full.stacks == nil {
		return false
	}
	for id, c := range short {
		if c.objects == 0 || !m.unsettled(id) {
			continue
		}
		var b counts
		if id < len(full.byShort) {
			b = full.byShort[id]
		}
		if b != c {
			return false
		}
	}
	return true
}

// read takes a short snapshot into buf for which full is current, reading
// the text profile again when it is not. A collection between the two reads
// publishes more to the second, so it reads both again until they agree,
// and reports false if they never do.
func (m *measurement) read(buf snapshot) (snapshot, bool) {
	for range 4 {
		buf = shortSnapshot(buf)
		if m.current(buf) {
			return buf, true
		}
		readFull()
	}
	return buf, false
}

func textSnapshot() map[string]tally {
	profile.Lock()
	defer profile.Unlock()
	defer stopRecording()()
	profile.text.Reset()
	if err := pprof.Lookup("allocs").WriteTo(&profile.text, 1); err != nil {
		panic("alloctest: reading the allocs profile: " + err.Error())
	}
	m := map[string]tally{}
	for line := range strings.SplitSeq(profile.text.String(), "\n") {
		// A record is "inuse objects: inuse bytes [alloc objects: alloc bytes] @ pc pc ...".
		counts, pcs, ok := strings.Cut(line, " @ ")
		if !ok || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "heap profile:") {
			continue
		}
		_, alloc, ok := strings.Cut(counts, "[")
		objects, size, ok2 := strings.Cut(strings.TrimSuffix(alloc, "]"), ": ")
		o, err := strconv.ParseUint(objects, 10, 64)
		n, err2 := strconv.ParseUint(size, 10, 64)
		if !ok || !ok2 || err != nil || err2 != nil {
			panic("alloctest: a record of the allocs profile does not parse: " + line)
		}
		c := m[pcs]
		if c.stack == nil {
			for f := range strings.FieldsSeq(pcs) {
				pc, err := strconv.ParseUint(strings.TrimPrefix(f, "0x"), 16, 64)
				if err != nil {
					panic("alloctest: a stack of the allocs profile does not parse: " + line)
				}
				c.stack = append(c.stack, uintptr(pc))
			}
		}
		c.bytes += n
		c.objects += o
		m[pcs] = c
	}
	return m
}

// verdict is how a stack is charged.
type verdict int

const (
	foreign  verdict = iota // allocated by code the window does not measure
	measured                // allocated by the target or a worker
	tooDeep                 // cut off before reaching any frame that decides
)

// charge sums the records that grew between two short snapshots, before and
// after, and whose stack belongs to the measurement. Where a short stack ends
// before any frame that decides, it reads the text profile, whose stacks are
// longer, charges those by what grew since full was read, and reports
// readText. It also returns each stack the text profile cut off before any
// frame that decides, rather than guessing at it.
func (m *measurement) charge(before, after snapshot) (c Count, deep []string, readText bool) {
	byFrames := map[string]int{}
	add := func(frames string, bytes, objects uint64) {
		c.Bytes += bytes
		c.Objects += objects
		// Two return addresses on one line name the same frames.
		i, ok := byFrames[frames]
		if !ok {
			i = len(c.Stacks)
			byFrames[frames] = i
			c.Stacks = append(c.Stacks, Stack{Frames: frames})
		}
		c.Stacks[i].Bytes += bytes
		c.Stacks[i].Objects += objects
	}
	var unsettled []int
	for id, a := range after {
		var b counts
		if id < len(before) {
			b = before[id]
		}
		if a == b {
			continue
		}
		switch v, frames := m.classify(profile.stacks[id], shortDepth); v {
		case measured:
			add(frames, a.bytes-b.bytes, a.objects-b.objects)
		case tooDeep:
			unsettled = append(unsettled, id)
		}
	}
	if len(unsettled) > 0 {
		if betweenReads != nil {
			betweenReads()
		}
		readText = true
		was := full.stacks
		now := readFull()
		profile.Lock()
		for k, a := range now {
			b := was[k]
			if a.counts == b.counts || !slices.Contains(unsettled, stackID(a.stack)) {
				continue
			}
			switch v, frames := m.classify(a.stack, profileDepth); v {
			case measured:
				add(frames, a.bytes-b.bytes, a.objects-b.objects)
			case tooDeep:
				deep = append(deep, frames)
			}
		}
		profile.Unlock()
	}
	slices.Sort(deep)
	slices.SortFunc(c.Stacks, func(a, b Stack) int {
		if a.Bytes != b.Bytes {
			return int(int64(b.Bytes) - int64(a.Bytes))
		}
		return strings.Compare(a.Frames, b.Frames)
	})
	return c, deep, readText
}

// classify walks stk from the allocation toward the root and decides at the
// first frame that settles it. A stack depth frames long may have been cut
// off. It also returns the frames it walked.
func (m *measurement) classify(stk []uintptr, depth int) (verdict, string) {
	var b strings.Builder
	frames := runtime.CallersFrames(stk)
	for {
		f, more := frames.Next()
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		fmt.Fprintf(&b, "%s (%s:%d)", f.Function, filepath.Base(f.File), f.Line)
		switch {
		case slices.Contains(bookkeepingFrames, f.Function):
			return foreign, b.String()
		case f.Function == m.target || slices.Contains(m.workers, f.Function):
			return measured, b.String()
		case slices.Contains(ownFrames, f.Function):
			return foreign, b.String()
		}
		if !more {
			break
		}
	}
	if len(stk) >= depth {
		return tooDeep, b.String()
	}
	return foreign, b.String()
}

// funcNames is the name a stack gives each function in fns.
func funcNames(t testing.TB, fns []any) []string {
	t.Helper()
	names := make([]string, len(fns))
	for i, fn := range fns {
		v := reflect.ValueOf(fn)
		if v.Kind() != reflect.Func || v.IsNil() {
			t.Fatalf("alloctest: worker %d is %T, not a function", i, fn)
		}
		f := runtime.FuncForPC(v.Pointer())
		if f == nil {
			t.Fatalf("alloctest: worker %d has no symbol", i)
		}
		// A method value's code is a wrapper named for the method with -fm.
		names[i] = strings.TrimSuffix(f.Name(), "-fm")
	}
	return names
}

// Diff lists the stacks whose allocation differs between two counts of the same
// work, for a test to fail with when two askings disagree. It is empty when
// they agree.
func Diff(a, b Count) string {
	type pair struct{ a, b Stack }
	m := map[string]*pair{}
	for _, s := range a.Stacks {
		m[s.Frames] = &pair{a: s}
	}
	for _, s := range b.Stacks {
		if p := m[s.Frames]; p != nil {
			p.b = s
		} else {
			m[s.Frames] = &pair{b: s}
		}
	}
	var out []string
	for frames, p := range m {
		if p.a.Bytes != p.b.Bytes || p.a.Objects != p.b.Objects {
			out = append(out, fmt.Sprintf("%d bytes in %d objects, then %d bytes in %d objects, from\n%s",
				p.a.Bytes, p.a.Objects, p.b.Bytes, p.b.Objects, indent(frames)))
		}
	}
	slices.Sort(out)
	return strings.Join(out, "\n")
}

func indent(s string) string {
	return "\t" + strings.ReplaceAll(s, "\n", "\n\t")
}

// String lists what c counted, stack by stack.
func (c Count) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%d bytes in %d objects", c.Bytes, c.Objects)
	for _, s := range c.Stacks {
		fmt.Fprintf(&b, "\n%d bytes in %d objects from\n%s", s.Bytes, s.Objects, indent(s.Frames))
	}
	return b.String()
}
