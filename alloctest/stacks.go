package alloctest

import (
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"unsafe"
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
	pkgPrefix + "funcNames", pkgPrefix + "read", pkgPrefix + "bucketID",
	pkgPrefix + "named", pkgPrefix + "(*measurement).charge",
	pkgPrefix + "(*measurement).classify", pkgPrefix + "readRecords",
	pkgPrefix + "(*Series).Run", pkgPrefix + "(*Series).Estimate",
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
// use a Series. A Series runs on one processor (GOMAXPROCS 1), so every
// call finds what the one before it, or the code between them, put in a
// pool's per-processor cache.
// Measurements must not overlap: one started while another runs fails t.
func Measure(t testing.TB, fn func(), workers ...any) Count {
	t.Helper()
	s := newSeries(t, workers)
	defer s.Stop()
	return s.Measure(fn)
}

// Series measures calls one after another, as Measure does each, with one
// collection between each call and the next, so what a call puts in a
// sync.Pool is in the pool's victim cache for the next. From NewSeries to Stop
// the process runs on one processor, and only those collections run on all of
// them, so code a test runs between calls uses the per-processor caches the
// calls use. Apart from those collections,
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
	SkipIfOff(t)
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
	s.last = read(profile.reads[0])
	s.spare = profile.reads[1]
	allowHeadroom()
	runtime.GOMAXPROCS(1)
	return s
}

// SkipEnv names the environment variable that, set to anything but "", makes
// every measurement skip its test, for a run that wants the other tests fast.
const SkipEnv = "ALLOCTEST_SKIP"

// SkipIfOff skips t when SkipEnv is set. Measure, NewSeries, and Zero call it;
// a test that does costly setup before measuring can call it first.
func SkipIfOff(t testing.TB) {
	t.Helper()
	if os.Getenv(SkipEnv) != "" {
		t.Skip("allocation measurements are off: " + SkipEnv + " is set")
	}
}

// Measure is what one call of fn allocates, counted as the package-level
// Measure counts it.
func (s *Series) Measure(fn func()) Count {
	s.t.Helper()
	if s.stopped {
		s.t.Fatal("alloctest: a measurement on a stopped Series")
	}
	// sync.Pool and the tiny allocator keep per-processor state, and a pool
	// keeps the first value each processor puts in it where no other
	// processor looks, so on several processors a call's count would depend
	// on where it and the code before it ran. The series holds one processor
	// for that, and lends the collection between calls all of them, since
	// the goroutine measuring waits in it. A rate of 1 records every
	// allocation from the first, whatever the sampling state the processor
	// held.
	runtime.MemProfileRate = 1
	fillTinyBlock()
	call(fn)
	runtime.MemProfileRate = s.rate
	runtime.GOMAXPROCS(s.procs)
	runtime.GC()
	runtime.GOMAXPROCS(1)
	after := read(s.spare)
	c, deep := s.m.charge(s.last, after)
	s.spare, s.last = s.last, after
	allowHeadroom()
	if len(deep) > 0 {
		s.t.Fatalf("alloctest: %d stack(s) that allocated during the measurement were deeper than the profile's %d frames, so whether the measured code made them is unknown:\n\n%s",
			len(deep), profileDepth, strings.Join(deep, "\n\n"))
	}
	return c
}

// Run calls fn as Measure does, with the same collection after it, but neither
// records nor counts what it allocates, so calls that warm what the measured
// ones draw on leave the process as a measured call would, for less.
func (s *Series) Run(fn func()) {
	s.t.Helper()
	if s.stopped {
		s.t.Fatal("alloctest: a call on a stopped Series")
	}
	fn()
	runtime.GOMAXPROCS(s.procs)
	runtime.GC()
	runtime.GOMAXPROCS(1)
	// What fn allocated is in the profile now, so the next measurement does
	// not charge it.
	s.last = read(s.last)
	allowHeadroom()
}

// Estimate is about how many bytes one call of fn allocates, charged as Measure
// charges them, from the profile sampling one allocation in about every rate
// bytes instead of every allocation. Sampling every allocation can cost more
// than the call itself does, while the error of an estimate stays a small part
// of a large total. It is for a bound far above what fn allocates, never a
// count to compare exactly. The rate is at most MaxEstimateRate.
func (s *Series) Estimate(fn func(), rate int) uint64 {
	s.t.Helper()
	if s.stopped {
		s.t.Fatal("alloctest: an estimate on a stopped Series")
	}
	if rate < 1 {
		s.t.Fatalf("alloctest: an estimate's rate is %d bytes, under 1", rate)
	}
	if rate > MaxEstimateRate {
		s.t.Fatalf("alloctest: an estimate's rate is %d bytes, past the %d the runtime samples at", rate, MaxEstimateRate)
	}
	before := readRecords(nil)
	runtime.MemProfileRate = rate
	// The runtime records the first allocation after the rate changes
	// whatever its size, so it would be weighted as a random sample that it
	// is not. This one takes that place, in a frame the estimate leaves out,
	// on the one processor the Series runs on.
	rateChangeSink.Store(new([8]*byte))
	call(fn)
	runtime.MemProfileRate = s.rate
	runtime.GOMAXPROCS(s.procs)
	runtime.GC()
	runtime.GOMAXPROCS(1)
	after := readRecords(nil)
	s.last = read(s.last)
	allowHeadroom()
	profile.Lock()
	defer profile.Unlock()
	var bytes float64
	var deep []string
	for stack, a := range after {
		grew := a.objects - before[stack].objects
		if grew <= 0 {
			continue
		}
		v, frames := s.m.classify(bucketID(unsafe.Slice(stack, a.depth)))
		if v == tooDeep {
			deep = append(deep, frames)
		}
		if v != measured {
			continue
		}
		// A sampled record stands for the allocations of its size the sampler
		// passed over: one is taken with probability 1-e^(-size/rate), as
		// runtime/pprof scales them.
		size := float64(a.size)
		bytes += float64(grew) * size / (1 - math.Exp(-size/float64(rate)))
	}
	if len(deep) > 0 {
		slices.Sort(deep)
		s.t.Fatalf("alloctest: %d stack(s) that allocated during the estimate were deeper than the profile's %d frames, so whether the measured code made them is unknown:\n\n%s",
			len(deep), profileDepth, strings.Join(deep, "\n\n"))
	}
	return uint64(bytes)
}

// rateChangeSink holds the allocation Estimate makes after changing the rate.
var rateChangeSink atomic.Pointer[[8]*byte]

// record is what one of the runtime's profile records has counted: its object
// size, the allocations of that size, and its stack's length.
type record struct {
	size, objects int64
	depth         int
}

// readRecords is every record of the allocation profile by its stack's first
// frame, the address the runtime keeps for the record's life.
func readRecords(into map[*uintptr]record) map[*uintptr]record {
	profile.Lock()
	defer profile.Unlock()
	n, ok := readMemProfile(profile.records, true)
	for !ok {
		profile.records = make([]memRecord, n+n/4+16)
		n, ok = readMemProfile(profile.records, true)
	}
	if into == nil {
		into = make(map[*uintptr]record, n)
	}
	for _, r := range profile.records[:n] {
		if len(r.Stack) > 0 {
			into[&r.Stack[0]] = record{r.ObjectSize, r.AllocObjects, len(r.Stack)}
		}
	}
	clear(profile.records)
	return into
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
	runtime.GOMAXPROCS(s.procs)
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

// counts is what the records of one stack add up to.
type counts struct{ bytes, objects uint64 }

// snapshot is a read of the allocation profile, summed by the number
// profile.stackIDs gives each stack.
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
	probe := depthProbe(4096)
	runtime.GC()
	depth := 0
	n, ok := readMemProfile(nil, true)
	var records []memRecord
	for !ok {
		records = make([]memRecord, n+n/4+64)
		n, ok = readMemProfile(records, true)
	}
	for _, r := range records[:n] {
		// The runtime's allocator can head the stack, before depthProbe.
		frames := runtime.CallersFrames(r.Stack[:min(len(r.Stack), 4)])
		for f, more := frames.Next(); ; f, more = frames.Next() {
			if f.Function == pkgPrefix+"depthProbe" {
				depth = max(depth, len(r.Stack))
				break
			}
			if !more {
				break
			}
		}
	}
	runtime.KeepAlive(probe)
	if depth == 0 {
		panic("alloctest: the allocs profile has no record of depthProbe's allocation")
	}
	return depth
}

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

// frame is one function of a stack, as a measurement names it.
type frame struct {
	function, file string
	line           int
}

var profile struct {
	sync.Mutex
	records []memRecord
	// byBucket numbers each of the runtime's records by the address of its
	// stack. The runtime keeps one record for each stack and object size and
	// never frees one, so this grows only with the stacks the process has
	// allocated from.
	byBucket map[*uintptr]int
	// stackIDs numbers each stack by its frames, and stacks holds each by
	// its number.
	stackIDs map[string]int
	stacks   [][]uintptr
	key      []byte
	// names holds each numbered stack's frames, named the first time a
	// measurement needs them, and nil until then.
	names [][]frame
	// reads are the snapshots a Series reads into, kept between Series so a
	// measurement allocates only for stacks the profile had not shown before.
	reads [2]snapshot
}

// stacksNamed counts the stacks whose frames a measurement has named, the
// costly part of attributing a stack, which happens once per stack.
var stacksNamed int

// bucketID is the number of the stack stk heads. profile is locked.
func bucketID(stk []uintptr) int {
	if id, ok := profile.byBucket[&stk[0]]; ok {
		return id
	}
	profile.key = profile.key[:0]
	for _, pc := range stk {
		profile.key = binary.LittleEndian.AppendUint64(profile.key, uint64(pc))
	}
	id, ok := profile.stackIDs[string(profile.key)]
	if !ok {
		if profile.stackIDs == nil {
			profile.stackIDs = map[string]int{}
			profile.byBucket = map[*uintptr]int{}
		}
		id = len(profile.stacks)
		profile.stackIDs[string(profile.key)] = id
		profile.stacks = append(profile.stacks, stk)
		profile.names = append(profile.names, nil)
	}
	profile.byBucket[&stk[0]] = id
	return id
}

// read sums every allocation the profile has recorded into into, by stack. It
// copies no stack and names no function, so its cost is a map lookup for each
// of the runtime's records.
func read(into snapshot) snapshot {
	profile.Lock()
	defer profile.Unlock()
	n, ok := readMemProfile(profile.records, true)
	for !ok {
		profile.records = make([]memRecord, n+n/4+16)
		n, ok = readMemProfile(profile.records, true)
	}
	records := profile.records[:n]
	for i := range records {
		if len(records[i].Stack) > 0 {
			bucketID(records[i].Stack)
		}
	}
	if k := len(profile.stacks); cap(into) < k {
		into = make(snapshot, k, k+k/4)
	} else {
		into = into[:k]
		clear(into)
	}
	for i := range records {
		r := &records[i]
		if len(r.Stack) == 0 {
			continue
		}
		c := &into[profile.byBucket[&r.Stack[0]]]
		c.bytes += uint64(r.AllocObjects * r.ObjectSize)
		c.objects += uint64(r.AllocObjects)
	}
	clear(records)
	return into
}

// named is stack id's frames, named once. profile is locked.
func named(id int) []frame {
	if profile.names[id] == nil {
		stacksNamed++
		frames := runtime.CallersFrames(profile.stacks[id])
		names := []frame{}
		for {
			f, more := frames.Next()
			names = append(names, frame{f.Function, filepath.Base(f.File), f.Line})
			if !more {
				break
			}
		}
		profile.names[id] = names
	}
	return profile.names[id]
}

// verdict is how a stack is charged.
type verdict int

const (
	foreign  verdict = iota // allocated by code the window does not measure
	measured                // allocated by the target or a worker
	tooDeep                 // cut off before reaching any frame that decides
)

// charge sums the records that grew between two snapshots, before and after,
// and whose stack belongs to the measurement. It also returns each stack the
// profile cut off before any frame that decides, rather than guessing at it.
func (m *measurement) charge(before, after snapshot) (c Count, deep []string) {
	profile.Lock()
	defer profile.Unlock()
	byFrames := map[string]int{}
	for id, a := range after {
		var b counts
		if id < len(before) {
			b = before[id]
		}
		if a == b {
			continue
		}
		v, frames := m.classify(id)
		switch v {
		case tooDeep:
			deep = append(deep, frames)
			continue
		case foreign:
			continue
		}
		bytes, objects := a.bytes-b.bytes, a.objects-b.objects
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
	slices.Sort(deep)
	slices.SortFunc(c.Stacks, func(a, b Stack) int {
		if a.Bytes != b.Bytes {
			return int(int64(b.Bytes) - int64(a.Bytes))
		}
		return strings.Compare(a.Frames, b.Frames)
	})
	return c, deep
}

// classify walks stack id from the allocation toward the root and decides at
// the first frame that settles it. A stack profileDepth frames long may have
// been cut off. It also returns the frames it walked, for a stack that is not
// foreign. profile is locked.
func (m *measurement) classify(id int) (verdict, string) {
	names := named(id)
	v, end, decided := foreign, len(names), false
walk:
	for i, f := range names {
		switch {
		case slices.Contains(bookkeepingFrames, f.function):
		case f.function == m.target || slices.Contains(m.workers, f.function):
			v = measured
		case slices.Contains(ownFrames, f.function):
		default:
			continue
		}
		end, decided = i+1, true
		break walk
	}
	if !decided && len(profile.stacks[id]) >= profileDepth {
		v = tooDeep
	}
	if v == foreign {
		return v, ""
	}
	var b strings.Builder
	for i, f := range names[:end] {
		if i > 0 {
			b.WriteByte('\n')
		}
		fmt.Fprintf(&b, "%s (%s:%d)", f.function, f.file, f.line)
	}
	return v, b.String()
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
