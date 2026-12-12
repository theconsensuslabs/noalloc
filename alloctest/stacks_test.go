package alloctest

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"slices"
	"strings"
	"sync"
	"testing"
	"unsafe"
)

var sink64 []byte

// shortDepth is how many frames runtime.MemProfile keeps of a stack, past
// which only the profile's full stacks show what called the allocation.
const shortDepth = len(runtime.MemProfileRecord{}.Stack0)

// alloc64 allocates one 64-byte object, which fills its size class exactly.
//
//go:noinline
func alloc64() { sink64 = make([]byte, 64) }

// threads is how many OS threads the runtime holds.
func threads() int {
	n, _ := runtime.ThreadCreateProfile(nil)
	return n
}

// lockThreads makes n goroutines hold OS threads of their own at once, then
// lets them go. Threads the process does not already hold are made for them.
//
//go:noinline
func lockThreads(n int) {
	var locked, done sync.WaitGroup
	release := make(chan struct{})
	locked.Add(n)
	done.Add(n)
	for range n {
		go holdThread(&locked, &done, release)
	}
	locked.Wait()
	close(release)
	done.Wait()
}

// holdThread holds an OS thread until release closes. Locking the first thread
// in a process starts a thread of the runtime's own, and blocking on release
// takes a wait record from the runtime's free list, so the runtime allocates
// its bookkeeping under this function's frame.
func holdThread(locked, done *sync.WaitGroup, release chan struct{}) {
	defer done.Done()
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	locked.Done()
	<-release
}

// OS threads the measured code makes the runtime start, and the runtime's other
// bookkeeping (see bookkeepingFrames), are not charged to it, even inside a worker whose allocations
// are. The first measurement starts 64 more threads than the process holds,
// each with a goroutine blocked on a channel; the second reuses the threads.
// Both count the same, which is what the code itself allocates, and no more.
func TestThreadsStartedInsideAMeasurementAreNotCounted(t *testing.T) {
	n := threads() + 64
	before := threads()
	lock := func() { lockThreads(n) }
	first := Measure(t, lock, holdThread)
	made := threads() - before
	second := Measure(t, lock, holdThread)
	if made < 32 {
		t.Fatalf("control: the first measurement made %d OS threads, want at least 32", made)
	}
	if first.Bytes != second.Bytes || first.Objects != second.Objects {
		t.Fatalf("a measurement that made %d OS threads counted differently from one that made none:\n%s", made, Diff(first, second))
	}
	t.Logf("%d threads made; both measurements: %v", made, first)
}

// A goroutine the test did not ask to measure allocates throughout the
// measurement, and none of it is counted.
func TestAnotherGoroutinesAllocationsAreNotCounted(t *testing.T) {
	stop, step := make(chan struct{}), make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		var keep [][]byte
		for i := 0; ; i++ {
			keep = append(keep[:0], make([]byte, 1024))
			if i%100 == 99 {
				select {
				case step <- struct{}{}:
				case <-stop:
					return
				}
			}
		}
	}()
	defer func() { close(stop); wg.Wait() }()
	c := Measure(t, func() {
		alloc64()
		// Let the other goroutine allocate 1,000 times inside the window.
		for range 10 {
			<-step
		}
	})
	if c.Bytes != 64 || c.Objects != 1 {
		t.Fatalf("want the 64 bytes in 1 object the measured code allocates, got %v", c)
	}
}

// worker allocates 128 bytes for each job.
func worker(jobs <-chan chan<- []byte) {
	for reply := range jobs {
		reply <- make([]byte, 128)
	}
}

var sinkJob []byte

// Work the measured code hands to a running worker goroutine is charged to it
// when the worker's function is named.
func TestWorkHandedToANamedWorkerIsCounted(t *testing.T) {
	jobs := make(chan chan<- []byte)
	defer close(jobs)
	go worker(jobs)
	reply := make(chan []byte)
	job := func() {
		jobs <- reply
		sinkJob = <-reply
	}
	job()
	with := Measure(t, job, worker)
	without := Measure(t, job)
	if with.Bytes != 128 || with.Objects != 1 {
		t.Errorf("with the worker named: want its 128 bytes in 1 object, got %v", with)
	}
	if without.Bytes != 0 || without.Objects != 0 {
		t.Errorf("without the worker named: want nothing, got %v", without)
	}
}

// deep allocates d frames below its first call.
//
//go:noinline
func deep(d int) {
	if d == 0 {
		alloc64()
		return
	}
	deep(d - 1)
}

var sinkDeepMB []byte

// deepMB allocates a megabyte d frames below its first call, which the profile
// records at any rate.
//
//go:noinline
func deepMB(d int) {
	if d == 0 {
		sinkDeepMB = make([]byte, 1<<20)
		return
	}
	deepMB(d - 1)
}

// A stack is charged the same at every depth the profile keeps, on either side
// of the 32 frames runtime.MemProfile keeps, and however much the deep stacks
// grew between measurements, inside a Series and outside one.
func TestEveryDepthIsChargedTheSame(t *testing.T) {
	for _, d := range []int{0, shortDepth - 6, shortDepth - 4, shortDepth - 2, shortDepth, shortDepth + 8, 60, profileDepth - 12} {
		t.Run(fmt.Sprint(d), func(t *testing.T) {
			deepMB(shortDepth + 20)
			if c := Measure(t, func() { deep(d) }); c.Bytes != 64 || c.Objects != 1 {
				t.Fatalf("a stack %d calls deep: %v, want 64 bytes in one object", d, c)
			}
			s := NewSeries(t)
			for i := range 4 {
				deepMB(shortDepth + 20 + i)
				if c := s.Measure(func() { deep(d) }); c.Bytes != 64 || c.Objects != 1 {
					t.Fatalf("call %d of a series, a stack %d calls deep: %v, want 64 bytes in one object", i, d, c)
				}
			}
			s.Stop()
			sinkDeepMB = nil
		})
	}
}

// Naming a stack's functions is the costly part of attributing it, and each
// stack is named once: after a round of measurements has seen every stack,
// another round of the same 100 measurements, of stacks shallower and deeper
// than runtime.MemProfile's 32 frames, numbers and names none of them. Stacks
// the profile held before the second round but that grew only outside every
// measurement until then, as another goroutine's can, are named in the second
// round, once each.
func TestEachStackIsNamedOnce(t *testing.T) {
	work := func() {
		alloc64()
		deep(shortDepth + 8)
		deep(60)
	}
	// Stacks no earlier run in this process has seen.
	base := elsewhereRuns * elsewhereStacks
	elsewhereRuns++
	second := false
	round := func() {
		s := NewSeries(t)
		for i := range 50 {
			if second && i == 25 {
				elsewhere(base)
			}
			s.Measure(work)
		}
		s.Stop()
		for range 50 {
			Measure(t, work)
		}
	}
	// The first round's first read numbers these stacks, outside every
	// measurement.
	elsewhere(base)
	// One call site, since where round is called from is part of every stack.
	var stacks, names int
	var was []bool
	for i := range 2 {
		if i == 1 {
			stacks, names, was = len(profile.stacks), stacksNamed, namedFlags()
			second = true
		}
		round()
	}
	named := namedSince(was)
	for _, fns := range named {
		if slices.Contains(fns, pkgPrefix+"alloc64") {
			t.Errorf("the second round named a stack of the measured work, which the first named:\n\t%s", strings.Join(fns, "\n\t"))
		}
	}
	late := 0
	for id, stk := range profile.stacks[:stacks] {
		if !was[id] && slices.Contains(funcsOf(stk), pkgPrefix+"allocElsewhere") {
			if _, ok := named[id]; !ok {
				t.Errorf("control: the second round did not name a stack another goroutine first grew in it:\n\t%s", strings.Join(funcsOf(stk), "\n\t"))
			}
			late++
		}
	}
	if late < elsewhereStacks {
		t.Errorf("control: the first round numbered and did not name %d stacks of another goroutine's, want at least %d", late, elsewhereStacks)
	}
	if n, want := stacksNamed-names, len(named); n != want {
		t.Errorf("the second round named stacks %d times, want once for each of the %d it named", n, want)
	}
	for _, stk := range profile.stacks[stacks:] {
		if fns := funcsOf(stk); slices.Contains(fns, pkgPrefix+"alloc64") {
			t.Errorf("the second round numbered a stack of the measured work anew:\n\t%s", strings.Join(fns, "\n\t"))
		}
	}
}

// elsewhereStacks is how many distinct stacks elsewhere allocates from.
const elsewhereStacks = 64

// elsewhereRuns is how many runs of TestEachStackIsNamedOnce this process has
// started.
var elsewhereRuns int

// elsewhere allocates once from each of elsewhereStacks distinct stacks on a
// goroutine of its own, recording each, and returns when it has. The stacks
// are the same for the same base whatever calls it, distinct for each base
// under 1<<16 / elsewhereStacks, and no measurement charges them.
func elsewhere(base int) {
	done := make(chan struct{})
	defer func(rate int) { runtime.MemProfileRate = rate }(runtime.MemProfileRate)
	runtime.MemProfileRate = 1
	go allocElsewhere(base, done)
	<-done
	stackSink = nil
}

// allocElsewhere is elsewhere's goroutine.
func allocElsewhere(base int, done chan struct{}) {
	for i := range elsewhereStacks {
		growBit(base+i, 16)
	}
	close(done)
}

// namedFlags is which of the profile's numbered stacks have been named.
func namedFlags() []bool {
	profile.Lock()
	defer profile.Unlock()
	was := make([]bool, len(profile.names))
	for id, n := range profile.names {
		was[id] = n != nil
	}
	return was
}

// namedSince is the functions of each stack named since was was taken, by
// the stack's number.
func namedSince(was []bool) map[int][]string {
	profile.Lock()
	defer profile.Unlock()
	out := map[int][]string{}
	for id, n := range profile.names {
		if n != nil && (id >= len(was) || !was[id]) {
			fns := make([]string, len(n))
			for i, f := range n {
				fns[i] = f.function
			}
			out[id] = fns
		}
	}
	return out
}

// funcsOf names each function of stk.
func funcsOf(stk []uintptr) []string {
	var names []string
	frames := runtime.CallersFrames(stk)
	for {
		f, more := frames.Next()
		names = append(names, f.Function)
		if !more {
			return names
		}
	}
}

// An allocation too deep for the profile to show whether the measured code made
// it fails the test, rather than going uncounted.
func TestAStackTooDeepToAttributeFails(t *testing.T) {
	if os.Getenv("ALLOCTEST_CHILD") == "1" {
		Measure(t, func() { deep(profileDepth + 10) })
		return
	}
	shallow := Measure(t, func() { deep(10) })
	if shallow.Bytes != 64 {
		t.Fatalf("control: a shallow stack should count its 64 bytes, got %v", shallow)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestAStackTooDeepToAttributeFails$", "-test.v")
	cmd.Env = append(os.Environ(), "ALLOCTEST_CHILD=1")
	out, err := cmd.CombinedOutput()
	if want := fmt.Sprintf("deeper than the profile's %d frames", profileDepth); err == nil || !strings.Contains(string(out), want) {
		t.Errorf("the child should fail naming the deep stack; err %v, output:\n%s", err, out)
	}
}

// A binary that records deeper stacks, as GODEBUG=profstackdepth or a test
// file's go:debug line sets, has a stack past the default 128 frames
// attributed rather than failed.
func TestADeeperProfileAttributesDeeperStacks(t *testing.T) {
	if os.Getenv("ALLOCTEST_CHILD") == "deep" {
		if c := Measure(t, func() { deep(300) }); c.Bytes != 64 {
			t.Fatalf("a stack 300 calls deep under a 512-frame profile should count its 64 bytes, got %v", c)
		}
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestADeeperProfileAttributesDeeperStacks$", "-test.v")
	cmd.Env = append(os.Environ(), "ALLOCTEST_CHILD=deep", "GODEBUG=profstackdepth=512")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("the child should pass; err %v, output:\n%s", err, out)
	}
}

// Two counts of different work list the stack that differs.
func TestDiffNamesTheStackThatDiffers(t *testing.T) {
	allocs := func(n int) func() {
		return func() {
			for range n {
				alloc64()
			}
		}
	}
	one := Measure(t, allocs(1))
	two := Measure(t, allocs(2))
	d := Diff(one, two)
	if !strings.Contains(d, "64 bytes in 1 objects, then 128 bytes in 2 objects") || !strings.Contains(d, "alloctest.alloc64") {
		t.Fatalf("Diff should name alloc64's stack:\n%s", d)
	}
	if Diff(one, one) != "" {
		t.Fatalf("a count should not differ from itself")
	}
}

var pool = sync.Pool{New: func() any { return new([64]byte) }}

// What a sync.Pool held before a measurement still serves inside it, so a warm
// path that takes from a pool measures as warm. One processor, so the Get
// runs on the processor that made the Put.
func TestAPoolFilledBeforeAMeasurementStillServes(t *testing.T) {
	if race {
		t.Skip("the race runtime's sync.Pool drops a quarter of what it is given")
	}
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))
	pool.Put(pool.Get())
	c := Measure(t, func() { pool.Put(pool.Get()) })
	if c.Objects != 0 {
		t.Fatalf("a Get from a filled pool allocated: %v", c)
	}
}

// Each call of a Series finds in a sync.Pool what the call before it put
// there, however many calls run, where two Measures in a row put two
// collections between the calls and empty the pool.
func TestASeriesKeepsWhatEachCallPutInAPool(t *testing.T) {
	if race {
		t.Skip("the race runtime's sync.Pool drops a quarter of what it is given")
	}
	pool.Put(pool.Get())
	s := NewSeries(t)
	for i := range 16 {
		if c := s.Measure(func() { pool.Put(pool.Get()) }); c.Objects != 0 {
			t.Fatalf("call %d of a series: a Get from the pool the call before filled allocated: %v", i, c)
		}
	}
	s.Stop()
	Measure(t, func() { pool.Put(pool.Get()) })
	if c := Measure(t, func() { pool.Put(pool.Get()) }); c.Objects != 1 {
		t.Fatalf("control: the second of two Measures should find the pool emptied, and allocated %v", c)
	}
}

// mbWorker allocates a megabyte for each job, which the profile records at
// any rate.
func mbWorker(jobs <-chan chan<- []byte) {
	for reply := range jobs {
		reply <- make([]byte, 1<<20)
	}
}

// A call a Series runs without measuring leaves the series as a measured call
// would: what it puts in a pool serves the next call, and nothing it or a
// named worker allocated is charged to the measurement after it.
func TestARunCallWarmsButIsNotCharged(t *testing.T) {
	if race {
		t.Skip("the race runtime's sync.Pool drops a quarter of what it is given")
	}
	jobs := make(chan chan<- []byte)
	defer close(jobs)
	go mbWorker(jobs)
	reply := make(chan []byte)
	job := func() {
		jobs <- reply
		sinkJob = <-reply
	}
	s := NewSeries(t, mbWorker)
	for i := range 4 {
		s.Run(func() {
			job()
			pool.Put(pool.Get())
		})
		if c := s.Measure(func() { pool.Put(pool.Get()) }); c.Objects != 0 {
			t.Fatalf("after run %d: %v, want nothing", i, c)
		}
	}
	if c := s.Measure(job); c.Bytes != 1<<20 {
		t.Fatalf("control: a measured job counts %v, want its megabyte", c)
	}
}

// A series that is not stopped is stopped when its test ends, so the next
// test can measure.
func TestASeriesLeftRunningStopsWithItsTest(t *testing.T) {
	t.Run("left running", func(t *testing.T) { NewSeries(t).Measure(func() {}) })
	Measure(t, func() {})
}

var sinkMB []byte

// A call that allocates past seriesHeadroom is collected while it runs, so its
// garbage does not pile up until it returns, and every byte is still charged.
func TestACallPastTheHeadroomIsCollectedWhileItRuns(t *testing.T) {
	const pieces = 4 * seriesHeadroom >> 20
	cycles := []metrics.Sample{{Name: "/gc/cycles/total:gc-cycles"}}
	var during uint64
	c := Measure(t, func() {
		metrics.Read(cycles)
		before := cycles[0].Value.Uint64()
		for range pieces {
			sinkMB = make([]byte, 1<<20)
		}
		metrics.Read(cycles)
		during = cycles[0].Value.Uint64() - before
	})
	sinkMB = nil
	if during < 3 {
		t.Errorf("%d collections ran while a call allocated %d MB with %d MB of headroom, want at least 3", during, pieces, seriesHeadroom>>20)
	}
	if c.Bytes < pieces<<20 {
		t.Errorf("charged %d bytes, want at least the %d the call allocated", c.Bytes, pieces<<20)
	}
}

var (
	sinkWord   *uint64
	sinkSmall  *[8]*int
	sinkLarge  []byte
	sinkMap    map[int]int
	sinkString string
	textBytes  = []byte("thirty-two bytes of string text.")
)

// allocKinds are calls that each allocate one kind of object, and whether the
// runtime packs it into a tiny block.
var allocKinds = []struct {
	name string
	fn   func()
	tiny bool
}{
	{"one word, pointer-free", func() { sinkWord = new(uint64) }, true},
	{"two words, pointer-free", func() { sinkWord = new(uint64); sinkWord = new(uint64) }, true},
	{"small, with pointers", func() { sinkSmall = new([8]*int) }, false},
	{"large", func() { sinkLarge = make([]byte, 64<<10) }, false},
	{"map", func() { sinkMap = make(map[int]int, 64) }, false},
	{"string conversion", func() { sinkString = string(textBytes) }, false},
}

// tinyObjects is how many objects Measure charges for n pointer-free objects
// of 8 bytes, which the runtime packs two to a 16-byte block outside -race.
func tinyObjects(n int) uint64 {
	if race {
		return uint64(n)
	}
	return uint64((n + 1) / 2)
}

// Every kind of allocation is charged the same on every call, whatever the
// code before the call allocated, and as many objects as AllocsPerRun counts
// apart from pointer-free objects under 16 bytes, which are charged by the
// 16-byte block they open.
func TestEveryKindIsChargedTheSameOnEveryCall(t *testing.T) {
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))
	for _, k := range allocKinds {
		t.Run(k.name, func(t *testing.T) {
			want := uint64(testing.AllocsPerRun(10, k.fn))
			if k.tiny {
				want = tinyObjects(int(want))
			}
			s := NewSeries(t)
			for i := range 6 {
				// Leave the processor's tiny block at a different offset
				// before each call.
				for range i {
					sinkWord = new(uint64)
				}
				done := make(chan struct{})
				go func() { sinkWord = new(uint64); close(done) }()
				<-done
				if c := s.Measure(k.fn); c.Objects != want {
					t.Fatalf("call %d: %d objects, want %d:\n%v", i, c.Objects, want, c)
				}
			}
			s.Stop()
		})
	}
}

// A pointer-free object under 16 bytes that fits in a tiny block another
// goroutine opened on the same processor during the call is not charged, as
// Count documents. Under -race nothing is packed, so it is.
func TestATinyObjectInABlockOpenedMidCallIsNotCharged(t *testing.T) {
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))
	openBlock, blockOpened := make(chan struct{}), make(chan struct{})
	go func() {
		for range openBlock {
			sinkWord = new(uint64)
			blockOpened <- struct{}{}
		}
	}()
	defer close(openBlock)
	want := uint64(0)
	if race {
		want = 1
	}
	for i := range 5 {
		c := Measure(t, func() {
			openBlock <- struct{}{}
			<-blockOpened
			sinkWord = new(uint64)
		})
		if c.Objects != want {
			t.Fatalf("call %d: %d objects, want %d:\n%v", i, c.Objects, want, c)
		}
	}
}

// Another goroutine allocating during the call, from a stack whose first 32
// frames are the measured code's, is not charged: only the full stack shows
// that it never passed through the measured call.
func TestAStackSharingTheMeasuredFirstFramesIsNotCharged(t *testing.T) {
	c := Measure(t, func() {
		deep(shortDepth + 4)
		done := make(chan struct{})
		go func() {
			deep(shortDepth + 4)
			close(done)
		}()
		<-done
	})
	// The channel and the goroutine's closure are the call's own.
	alone := Measure(t, func() {
		done := make(chan struct{})
		go func() { close(done) }()
		<-done
	})
	if c.Bytes-alone.Bytes != 64 || c.Objects-alone.Objects != 1 {
		t.Fatalf("%v\nagainst the call without its allocations: %v; want 64 bytes in one object more", c, alone)
	}
}

var stackSink [][]byte

// grow adds stacks 0 to n-1 to the profile, each a distinct stack.
func grow(n int) {
	defer func(rate int) { runtime.MemProfileRate = rate }(runtime.MemProfileRate)
	runtime.MemProfileRate = 1
	for i := range n {
		growBit(i, 10)
	}
	stackSink = nil
	runtime.GC()
}

// growBit allocates through one of two frames for each of b's low k bits, so
// each b under 1<<k allocates from a stack of its own.
func growBit(b, k int) {
	switch {
	case k == 0:
		stackSink = append(stackSink, make([]byte, 24))
	case b&1 == 0:
		growZero(b>>1, k-1)
	default:
		growOne(b>>1, k-1)
	}
}

//go:noinline
func growZero(b, k int) { growBit(b, k) }

//go:noinline
func growOne(b, k int) { growBit(b, k) }

// What a measurement does of its own does not grow with the number of stacks
// the profile has recorded: once the profile's stacks are known, 4
// measurements number and name none of the stacks the test put there, at 64,
// 256, and 1,024 distinct stacks. Numbering a new stack and naming one are the
// only work a measurement allocates for. Stacks that are new to the profile,
// such as the runtime's own or those of the measurement's bookkeeping, are each
// numbered once whenever they appear, and named once when a measurement first
// sees them grow, which no profile size changes.
func TestAMeasurementsOwnCostDoesNotGrowWithTheProfile(t *testing.T) {
	const self = pkgPrefix + "TestAMeasurementsOwnCostDoesNotGrowWithTheProfile"
	// The test's own stacks, apart from those through a measurement.
	own := func(fns []string) bool {
		return slices.Contains(fns, self) && !slices.Contains(fns, pkgPrefix+"Measure")
	}
	for _, n := range []int{64, 256, 1024} {
		grow(n)
		var stacks, names int
		var was []bool
		for i := range 8 {
			if i == 4 {
				if len(profile.stacks) < n {
					t.Fatalf("control: the profile holds %d stacks after growing to %d", len(profile.stacks), n)
				}
				stacks, names, was = len(profile.stacks), stacksNamed, namedFlags()
			}
			Measure(t, alloc64)
		}
		var b strings.Builder
		copied, renamed := 0, 0
		for _, stk := range profile.stacks[stacks:] {
			if fns := funcsOf(stk); own(fns) {
				copied++
				fmt.Fprintf(&b, "\t%s\n\n", strings.Join(fns, "\n\t"))
			}
		}
		named := namedSince(was)
		for _, fns := range named {
			if own(fns) {
				renamed++
				fmt.Fprintf(&b, "\t%s\n\n", strings.Join(fns, "\n\t"))
			}
		}
		if copied != 0 || renamed != 0 {
			t.Fatalf("with %d stacks in the profile, 4 measurements numbered %d and named %d of the test's stacks, want none; the stacks:\n%s", n, copied, renamed, b.String())
		}
		if r := stacksNamed - names; r != len(named) {
			t.Fatalf("with %d stacks in the profile, 4 measurements named stacks %d times, want once for each of the %d they named", n, r, len(named))
		}
	}
}

// liveHeap is what the heap holds after a collection, in bytes.
func liveHeap() uint64 {
	runtime.GC()
	live := []metrics.Sample{{Name: "/gc/heap/live:bytes"}}
	metrics.Read(live)
	return live[0].Value.Uint64()
}

// A test that measures many times holds no more than one that measures a few
// times: nothing a finished measurement read from the profile outlives it. The
// buffer every measurement reads the profile into is shared and grows with the
// profile, so its growth is not counted.
func TestMeasurementsHoldNothingOnceTheyReturn(t *testing.T) {
	held := func(measures int) uint64 {
		var grown uint64
		t.Run(fmt.Sprint(measures), func(t *testing.T) {
			before, buffer := liveHeap(), cap(profile.records)
			for range measures {
				Measure(t, alloc64)
			}
			after := liveHeap() - uint64(cap(profile.records)-buffer)*uint64(unsafe.Sizeof(memRecord{}))
			grown = max(after, before) - before
		})
		return grown
	}
	one, sixteen := held(16), held(256)
	if sixteen > one+256<<10 {
		t.Fatalf("the heap grew %d bytes over 16 measurements and %d over 256, want no more than 256 KB more", one, sixteen)
	}
}

// A measurement leaves the memory limit as it found it.
func TestAMeasurementRestoresTheMemoryLimit(t *testing.T) {
	const limit = 3 << 30
	was := debug.SetMemoryLimit(limit)
	t.Cleanup(func() { debug.SetMemoryLimit(was) })
	Measure(t, func() {})
	if got := debug.SetMemoryLimit(-1); got != limit {
		t.Fatalf("the memory limit is %d after Measure, want the %d it was before", got, limit)
	}
}

// A measurement leaves the profile rate as it found it, so tests that run
// after one in the same binary are not slowed by recording every allocation.
func TestAMeasurementRestoresTheProfileRate(t *testing.T) {
	was := runtime.MemProfileRate
	t.Cleanup(func() { runtime.MemProfileRate = was })
	const rate = 4096
	runtime.MemProfileRate = rate
	Measure(t, func() {})
	if got := runtime.MemProfileRate; got != rate {
		t.Fatalf("MemProfileRate is %d after Measure, want the %d it was before", got, rate)
	}
}

// A measurement's calls, and what a test runs between a series' calls, run on
// one processor, so a sync.Pool's per-processor cache, which only its own
// processor reads, serves every call; GOMAXPROCS is as it was once the
// measurement ends.
func TestAMeasurementRunsOnOneProcessor(t *testing.T) {
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(4))
	var inside, between []int
	s := NewSeries(t)
	for range 3 {
		between = append(between, runtime.GOMAXPROCS(0))
		s.Measure(func() { inside = append(inside, runtime.GOMAXPROCS(0)) })
	}
	s.Stop()
	Measure(t, func() { inside = append(inside, runtime.GOMAXPROCS(0)) })
	if !slices.Equal(inside, []int{1, 1, 1, 1}) {
		t.Errorf("GOMAXPROCS inside the measured calls was %v, want 1 in each", inside)
	}
	// What runs between a Series' calls shares their per-processor caches.
	if !slices.Equal(between, []int{1, 1, 1}) {
		t.Errorf("GOMAXPROCS between a series' calls was %v, want 1 each time", between)
	}
	if got := runtime.GOMAXPROCS(0); got != 4 {
		t.Errorf("GOMAXPROCS is %d after the measurements, want the 4 it was before", got)
	}
}

// With SkipEnv set, every way to measure skips its test before measuring.
func TestSkipEnvSkipsEveryMeasurement(t *testing.T) {
	t.Setenv(SkipEnv, "1")
	ran := false
	for name, measure := range map[string]func(t *testing.T){
		"Measure":   func(t *testing.T) { Measure(t, func() { ran = true }) },
		"Bytes":     func(t *testing.T) { Bytes(t, func() { ran = true }) },
		"Objects":   func(t *testing.T) { Objects(t, func() { ran = true }) },
		"NewSeries": func(t *testing.T) { NewSeries(t).Measure(func() { ran = true }) },
		"Zero":      func(t *testing.T) { Zero(t, "nothing", func() { ran = true }) },
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if !t.Skipped() {
					t.Errorf("%s did not skip with %s set", name, SkipEnv)
				}
			}()
			measure(t)
		})
	}
	if ran {
		t.Error("a measurement called its function with " + SkipEnv + " set")
	}
}

var sinkEstimate [][]byte

// allocMixed allocates objects of several sizes, small and large, keeping
// them live until the next call.
//
//go:noinline
func allocMixed() {
	sinkEstimate = sinkEstimate[:0]
	for i := range 4_000 {
		sinkEstimate = append(sinkEstimate, make([]byte, []int{48, 512, 4096, 70_000}[i%4]))
	}
}

// An estimate of a call that allocates about 75MB in objects from 48 bytes to
// 70KB comes within a tenth of what Measure counts, while another goroutine
// allocates throughout it and is not charged.
func TestAnEstimateIsNearTheCountAndChargesOnlyTheCall(t *testing.T) {
	stop, step := make(chan struct{}), make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		var keep [][]byte
		for i := 0; ; i++ {
			keep = append(keep[:0], make([]byte, 64<<10))
			select {
			case step <- struct{}{}:
			case <-stop:
				return
			}
		}
	}()
	defer func() { close(stop); wg.Wait() }()
	fn := func() {
		allocMixed()
		// Let the other goroutine allocate inside the window.
		for range 200 {
			<-step
		}
	}
	exact := Bytes(t, fn)
	s := NewSeries(t)
	defer s.Stop()
	for _, rate := range []int{16 << 10, 64 << 10} {
		est := s.Estimate(fn, rate)
		if diff := int64(est) - int64(exact); diff > int64(exact/10) || -diff > int64(exact/10) {
			t.Errorf("sampling every %d bytes estimates %d bytes, past a tenth from the %d Measure counts", rate, est, exact)
		}
		t.Logf("sampling every %d bytes: %d bytes estimated, %d counted", rate, est, exact)
	}
	if runtime.MemProfileRate != s.rate {
		t.Errorf("after an estimate the profile rate is %d, want %d", runtime.MemProfileRate, s.rate)
	}
}

// estimateSink keeps what the estimate tests allocate on the heap.
var estimateSink []any

// An estimate charges a call no allocation it did not draw at random. At the
// largest rate, a random draw falls on one 8-byte object about once in 14.7
// million calls, so the estimate is zero; an allocation the profile recorded
// for any other reason, such as the first one after the rate changes, would
// be weighted as a sample and charged a whole interval.
func TestAnEstimateChargesOnlyRandomSamples(t *testing.T) {
	SkipIfOff(t)
	s := NewSeries(t)
	defer s.Stop()
	for name, fn := range map[string]func(){
		"nothing":           func() {},
		"one 8-byte object": func() { estimateSink = append(estimateSink[:0], new(*byte)) },
	} {
		if est := s.Estimate(fn, MaxEstimateRate); est != 0 {
			t.Errorf("%s: estimated %d bytes, want 0", name, est)
		}
	}
}

// An estimate refuses a rate the runtime does not sample at, rather than
// weighting each sample by a rate the runtime caps.
func TestAnEstimateRefusesARatePastTheRuntimeCap(t *testing.T) {
	SkipIfOff(t)
	if os.Getenv("ALLOCTEST_RATE_PAST_CAP") != "" {
		s := NewSeries(t)
		defer s.Stop()
		s.Estimate(func() { estimateSink = append(estimateSink[:0], make([]byte, 64<<20)) }, MaxEstimateRate+1)
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestAnEstimateRefusesARatePastTheRuntimeCap$", "-test.v")
	cmd.Env = append(os.Environ(), "ALLOCTEST_RATE_PAST_CAP=1")
	out, err := cmd.CombinedOutput()
	if want := "past the 117440512 the runtime samples at"; err == nil || !strings.Contains(string(out), want) {
		t.Errorf("an estimate at a rate past the runtime cap should fail naming it; err %v, output:\n%s", err, out)
	}
}

// atDepth calls fn d frames below its first call, allocating nothing itself.
//
//go:noinline
func atDepth(d int, fn func()) {
	if d == 0 {
		fn()
		return
	}
	atDepth(d-1, fn)
}

// chargingEntryPoints are the ways to charge a call's allocations to it.
var chargingEntryPoints = map[string]func(t *testing.T, fn func()){
	"Measure":         func(t *testing.T, fn func()) { Measure(t, fn) },
	"Series.Measure":  func(t *testing.T, fn func()) { NewSeries(t).Measure(fn) },
	"Series.Estimate": func(t *testing.T, fn func()) { NewSeries(t).Estimate(fn, 4096) },
}

// Every way to charge a call fails its test on a stack deeper than the
// profile keeps, rather than leaving out what that stack allocated.
func TestEveryEntryPointFailsOnAStackTooDeepToAttribute(t *testing.T) {
	SkipIfOff(t)
	if name := os.Getenv("ALLOCTEST_DEEP_ENTRY"); name != "" {
		chargingEntryPoints[name](t, func() { deepMB(profileDepth + 10) })
		return
	}
	for name := range chargingEntryPoints {
		t.Run(name, func(t *testing.T) {
			cmd := exec.Command(os.Args[0], "-test.run=^TestEveryEntryPointFailsOnAStackTooDeepToAttribute$", "-test.v")
			cmd.Env = append(os.Environ(), "ALLOCTEST_DEEP_ENTRY="+name)
			out, err := cmd.CombinedOutput()
			if want := fmt.Sprintf("deeper than the profile's %d frames", profileDepth); err == nil || !strings.Contains(string(out), want) {
				t.Errorf("%s on a stack too deep to attribute should fail naming it; err %v, output:\n%s", name, err, out)
			}
		})
	}
}

// seriesMethods are the calls a Series offers between measurements.
var seriesMethods = map[string]func(s *Series){
	"Measure":  func(s *Series) { s.Measure(func() {}) },
	"Run":      func(s *Series) { s.Run(func() {}) },
	"Estimate": func(s *Series) { s.Estimate(func() {}, 4096) },
}

// Whatever a Series method allocates for itself is not charged to the next
// measurement, even in a test running deeper than the profile keeps, where an
// allocation the package does not claim as its own would fail as too deep.
func TestNoSeriesMethodChargesTheNextMeasurement(t *testing.T) {
	defer func(rate int) { runtime.MemProfileRate = rate }(runtime.MemProfileRate)
	runtime.MemProfileRate = 1
	for name, method := range seriesMethods {
		t.Run(name, func(t *testing.T) {
			atDepth(profileDepth+5, func() {
				s := NewSeries(t)
				defer s.Stop()
				s.Measure(func() {})
				method(s)
				if c := s.Measure(func() {}); c.Bytes != 0 || c.Objects != 0 {
					t.Errorf("after %s, a call that allocates nothing measured %v", name, c)
				}
			})
		})
	}
}

// With SkipEnv set, the suite skips what it measures and fails nothing,
// including tests that run a measurement in a child of the test binary.
func TestTheSuitePassesWithMeasurementsOff(t *testing.T) {
	SkipIfOff(t)
	cmd := exec.Command(os.Args[0], "-test.v")
	cmd.Env = append(os.Environ(), SkipEnv+"=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("with %s set the suite fails: %v\n%s", SkipEnv, err, out)
	}
}
