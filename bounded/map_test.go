package bounded

import (
	"fmt"
	"maps"
	"math"
	"math/rand/v2"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/theconsensuslabs/noalloc/alloctest"
)

type pair struct {
	a int
	b string
}

// TestMapMatchesAGoMap runs random sets, gets, deletes, and clears against a
// Map and a Go map with the same limit, checking every answer and the
// contents after each step.
func TestMapMatchesAGoMap(t *testing.T) {
	for _, limit := range []int{1, 2, 7, 64} {
		r := rand.New(rand.NewPCG(uint64(limit), 1))
		var m Map[int, int]
		m.Reset(limit)
		model, full := map[int]int{}, false
		for step := range 20000 {
			k := r.IntN(3 * limit)
			switch op := r.IntN(10); {
			case op < 5:
				v := r.Int()
				_, had := model[k]
				fits := had || len(model) < limit
				if fits {
					model[k] = v
				} else {
					full = true
				}
				if got := m.TrySet(k, v); got != fits {
					t.Fatalf("limit %d step %d: Set(%d) = %v, want %v", limit, step, k, got, fits)
				}
			case op < 8:
				delete(model, k)
				m.Delete(k)
			case op < 9:
				want, wantOK := model[k]
				if got, ok := m.Get(k); ok != wantOK || got != want {
					t.Fatalf("limit %d step %d: Get(%d) = %d, %v; want %d, %v", limit, step, k, got, ok, want, wantOK)
				}
			default:
				clear(model)
				full = false
				m.Clear()
			}
			if m.Len() != len(model) || m.Full() != full {
				t.Fatalf("limit %d step %d: len %d full %v, want %d %v", limit, step, m.Len(), m.Full(), len(model), full)
			}
			seen := 0
			for k, v := range m.All() {
				seen++
				if want, ok := model[k]; !ok || want != v {
					t.Fatalf("limit %d step %d: All yields %d=%d, the model holds %d, %v", limit, step, k, v, want, ok)
				}
			}
			if seen != len(model) {
				t.Fatalf("limit %d step %d: All yields %d entries, want %d", limit, step, seen, len(model))
			}
		}
	}
}

func TestMapTakesStructKeys(t *testing.T) {
	var m Map[pair, int]
	m.Reset(4)
	m.Set(pair{1, "a"}, 1)
	m.Set(pair{1, "b"}, 2)
	if v, ok := m.Get(pair{1, "b"}); !ok || v != 2 {
		t.Errorf("Get(pair{1, b}) = %d, %v; want 2, true", v, ok)
	}
	if _, ok := m.Get(pair{2, "a"}); ok {
		t.Error("Get of a key never set found one")
	}
}

func TestANeverResetMapHoldsNothing(t *testing.T) {
	var m Map[string, int]
	if m.TrySet("a", 1) || !m.Full() {
		t.Error("Set on a Map never reset fit")
	}
	if _, ok := m.Get("a"); ok {
		t.Error("Get on a Map never reset found a key")
	}
	m.Delete("a")
}

// A Set of a new key that does not fit panics when built with -tags
// boundedstrict and returns false otherwise, whether the Map is full or was
// never reset, and leaves the Map as TrySet would.
func TestASetThatDoesNotFitPanicsOnlyWhenStrict(t *testing.T) {
	var full Map[int, int]
	full.Reset(1)
	full.Set(1, 1)
	for name, m := range map[string]*Map[int, int]{"full": &full, "never reset": new(Map[int, int])} {
		panicked, fit := true, false
		func() {
			defer func() {
				if recover() == nil {
					panicked = false
				}
			}()
			fit = m.Set(2, 2)
		}()
		if panicked != strictSet || fit {
			t.Errorf("%s: a Set that did not fit panicked %v (strict %v), fit %v", name, panicked, strictSet, fit)
		}
		if !m.Full() || m.TrySet(2, 2) {
			t.Errorf("%s: after the Set, Full %v", name, m.Full())
		}
		if _, ok := m.Get(2); ok {
			t.Errorf("%s: the key that did not fit was added", name)
		}
	}
	if !full.Set(1, 10) {
		t.Error("a Set of a key a full Map holds did not fit")
	}
}

// Every size a Map or a MapPool can be made for returns or panics, the sizes
// too large to allocate included, and each holds its entries in the fewest
// groups that hold them.
func TestEveryMapSizeReturnsOrPanics(t *testing.T) {
	for n := -1; n <= 1<<12; n++ {
		g := groupsFor(n)
		if g&(g-1) != 0 || g*groupLoad < n || (g > 1 && g/2*groupLoad >= n) {
			t.Fatalf("groupsFor(%d) = %d", n, g)
		}
	}
	makers := map[string]func(n int){
		"Reset":      func(n int) { var m Map[int, int]; m.Reset(n) },
		"NewMapPool": func(n int) { NewMapPool[int, int](n, 1) },
		"ResetFrom": func(n int) {
			var r Region
			r.Reset(1 << 20)
			var m Map[int, int]
			m.ResetFrom(&r, NewMapPool[int, int](n, 1))
		},
	}
	for name, build := range makers {
		for _, n := range []int{math.MaxInt, math.MaxInt / 2, 7<<60 + 1} {
			done := make(chan struct{})
			go func() {
				defer close(done)
				defer func() { recover() }()
				build(n)
			}()
			select {
			case <-done:
			case <-time.After(time.Minute):
				t.Fatalf("%s(%d) neither returned nor panicked", name, n)
			}
		}
	}
}

// TestMapClearsAcrossTheGenerationWrap clears a Map through the last
// generation, where an old slot would otherwise read as current.
func TestMapClearsAcrossTheGenerationWrap(t *testing.T) {
	var m Map[int, int]
	m.Reset(4)
	m.gen = math.MaxUint32 - 2
	for range 4 {
		m.Set(1, 1)
		m.Clear()
	}
	if _, ok := m.Get(1); ok || m.Len() != 0 || m.gen == 0 {
		t.Errorf("after clears across the wrap: found a cleared key or gen %d", m.gen)
	}
	m.Set(2, 2)
	if v, ok := m.Get(2); !ok || v != 2 {
		t.Errorf("after the wrap: Get(2) = %d, %v", v, ok)
	}
}

// TestADroppedMapHoldsNothing drops a Map holding pointers: every slot reads
// as zero, so the Map keeps nothing alive, and it takes entries again.
func TestADroppedMapHoldsNothing(t *testing.T) {
	var m Map[int, *pair]
	m.Reset(4)
	for i := range 4 {
		m.Set(i, &pair{a: i})
	}
	m.Drop()
	var zero group[int, *pair]
	for i, g := range m.groups {
		if g != zero {
			t.Fatalf("group %d still holds %+v after Drop", i, g)
		}
	}
	if m.Len() != 0 || m.Full() {
		t.Errorf("after Drop: Len %d, Full %v", m.Len(), m.Full())
	}
	if _, ok := m.Get(1); ok {
		t.Error("a dropped key was found")
	}
	if !m.Set(5, &pair{a: 5}) {
		t.Error("a dropped Map took no entry")
	}
	if v, ok := m.Get(5); !ok || v.a != 5 {
		t.Errorf("after Drop: Get(5) = %v, %v", v, ok)
	}
}

func TestMapAllocatesNothing(t *testing.T) {
	var m Map[string, int]
	m.Reset(16)
	keys := []string{"a", "bb", "ccc", "dddd", "eeeee"}
	sum := 0
	alloctest.Zero(t, "a round of sets, gets, a range, a delete, a clear, and a drop", func() {
		for i, k := range keys {
			m.Set(k, i)
		}
		for _, k := range keys {
			v, _ := m.Get(k)
			sum += v
		}
		for _, v := range m.All() {
			sum += v
		}
		m.Delete("ccc")
		m.Clear()
		m.Drop()
	})
}

var mapSink int

// probeCost is how many groups a lookup of k reads and how many keys it
// compares, following the steps find takes.
func probeCost[K comparable, V any](m *Map[K, V], k K) (groups, keys int) {
	gi, tag := m.split(m.hash(k))
	mask := len(m.groups) - 1
	for step := 0; step <= mask; step++ {
		groups++
		g := &m.groups[gi]
		if g.gen != m.gen {
			return
		}
		for match := matchTag(g.ctrl, tag); match != 0; match &= match - 1 {
			keys++
			if g.entries[slotAt(match)].key == k {
				return
			}
		}
		if g.passed == 0 {
			return
		}
		gi = (gi + step + 1) & mask
	}
	return
}

// benchKeys is n integer keys spread over 64 bits and n 27-byte strings,
// each from off on.
func benchKeys(n, off int) ([]uint64, []string) {
	ints, strs := make([]uint64, n), make([]string, n)
	for i := range n {
		ints[i] = uint64(i+off) * 0x9e3779b97f4a7c15
		strs[i] = "project/path/file-" + strconv.Itoa(1e8 + i + off)[1:] + ".go"
	}
	return ints, strs
}

// BenchmarkMapAgainstGoMap times sets into an emptied Map and an emptied Go
// map made for the same entries, then lookups of keys each holds (hit) and
// of keys neither holds (miss), for 1,024 and 65,536 integer and string
// keys. Lookups of a Map also report the groups read and keys compared per
// lookup.
func BenchmarkMapAgainstGoMap(b *testing.B) {
	for _, n := range []int{1 << 10, 1 << 16} {
		hitInts, hitStrs := benchKeys(n, 0)
		missInts, missStrs := benchKeys(n, 1<<26)
		b.Run("uint64/n="+strconv.Itoa(n), func(b *testing.B) { mapAgainstGoMap(b, hitInts, missInts) })
		b.Run("string/n="+strconv.Itoa(n), func(b *testing.B) { mapAgainstGoMap(b, hitStrs, missStrs) })
	}
}

func mapAgainstGoMap[K comparable](b *testing.B, hit, miss []K) {
	n := len(hit)
	perKey := func(b *testing.B) {
		b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N*n), "ns/key")
	}
	probes := func(b *testing.B, m *Map[K, int], keys []K) {
		groups, compared := 0, 0
		for _, k := range keys {
			g, c := probeCost(m, k)
			groups += g
			compared += c
		}
		b.ReportMetric(float64(groups)/float64(n), "groups/lookup")
		b.ReportMetric(float64(compared)/float64(n), "keys/lookup")
	}
	var m Map[K, int]
	m.Reset(n)
	g := make(map[K]int, n)
	b.Run("set/bounded", func(b *testing.B) {
		for b.Loop() {
			m.Clear()
			for i, k := range hit {
				m.Set(k, i)
			}
		}
		perKey(b)
	})
	b.Run("set/go", func(b *testing.B) {
		for b.Loop() {
			clear(g)
			for i, k := range hit {
				g[k] = i
			}
		}
		perKey(b)
	})
	// The lookups read maps filled here, so they hold hit whichever of the
	// benchmarks above ran.
	m.Clear()
	clear(g)
	for i, k := range hit {
		m.Set(k, i)
		g[k] = i
	}
	for name, keys := range map[string][]K{"hit": hit, "miss": miss} {
		b.Run(name+"/bounded", func(b *testing.B) {
			for b.Loop() {
				s := 0
				for _, k := range keys {
					v, _ := m.Get(k)
					s += v
				}
				mapSink = s
			}
			perKey(b)
			probes(b, &m, keys)
		})
		b.Run(name+"/go", func(b *testing.B) {
			for b.Loop() {
				s := 0
				for _, k := range keys {
					s += g[k]
				}
				mapSink = s
			}
			perKey(b)
		})
	}
}

// matchesGoMap runs the same random sets, gets, deletes, and clears on a Map
// and a Go map, keyed by key(i) for i below 300, and fails where they differ.
func matchesGoMap[K comparable](t *testing.T, key func(i int) K) {
	t.Helper()
	rng := rand.New(rand.NewPCG(3, 4))
	var m Map[K, int]
	m.Reset(256)
	want := map[K]int{}
	for step := range 20000 {
		k := key(rng.IntN(300))
		switch rng.IntN(8) {
		case 0, 1, 2:
			if _, ok := want[k]; ok || len(want) < m.Limit() {
				want[k] = step
				if !m.Set(k, step) {
					t.Fatalf("step %d: Set(%v) did not fit with %d of %d entries", step, k, m.Len(), m.Limit())
				}
			}
		case 3, 4:
			delete(want, k)
			m.Delete(k)
		case 5:
			if rng.IntN(100) == 0 {
				clear(want)
				m.Clear()
			}
		default:
			v, ok := m.Get(k)
			if w, wok := want[k]; v != w || ok != wok {
				t.Fatalf("step %d: Get(%v) = %d, %v; want %d, %v", step, k, v, ok, w, wok)
			}
		}
		if m.Len() != len(want) {
			t.Fatalf("step %d: %d entries, want %d", step, m.Len(), len(want))
		}
	}
}

// Every way a key is hashed, the integer fast paths and maphash for the rest,
// sets, gets, deletes, and clears as a Go map does.
func TestEachKeyTypeMatchesAGoMap(t *testing.T) {
	t.Run("uint32", func(t *testing.T) { matchesGoMap(t, func(i int) uint32 { return uint32(i) << 20 }) })
	t.Run("uint64", func(t *testing.T) { matchesGoMap(t, func(i int) uint64 { return uint64(i) << 40 }) })
	t.Run("int", func(t *testing.T) { matchesGoMap(t, func(i int) int { return -i * 1024 }) })
	t.Run("int64", func(t *testing.T) { matchesGoMap(t, func(i int) int64 { return int64(i) * 7 }) })
	t.Run("string", func(t *testing.T) { matchesGoMap(t, func(i int) string { return strconv.Itoa(i) }) })
	type pair struct{ a, b int32 }
	t.Run("struct", func(t *testing.T) { matchesGoMap(t, func(i int) pair { return pair{int32(i), -int32(i)} }) })
}

// longestProbe is the most groups any key of m passes before the group it
// is in.
func longestProbe[K comparable, V any](m *Map[K, V]) int {
	longest := 0
	for gi := range m.groups {
		g := &m.groups[gi]
		if g.gen != m.gen {
			continue
		}
		for full := matchFull(g.ctrl); full != 0; full &= full - 1 {
			longest = max(longest, stepsTo(m, m.hash(g.entries[slotAt(full)].key), gi))
		}
	}
	return longest
}

// stepsTo is how many groups the probe sequence of hash h passes before it
// reaches group gi, or -1 if it never does.
func stepsTo[K comparable, V any](m *Map[K, V], h uint64, gi int) int {
	pi, _ := m.split(h)
	mask := len(m.groups) - 1
	for step := 0; step <= mask; step++ {
		if pi == gi {
			return step
		}
		pi = (pi + step + 1) & mask
	}
	return -1
}

// Integer keys that differ only in their high bits, or only by a stride of a
// power of two, still spread across the groups: a hash that kept their low
// bits would put them all on one probe.
func TestIntegerKeysSpreadAcrossSlots(t *testing.T) {
	const n = 512
	spread := func(t *testing.T, name string, longest int) {
		t.Helper()
		if longest > 8 {
			t.Errorf("%s: a key passes %d groups before its own, want at most 8", name, longest)
		}
	}
	shapes := map[string]func(i int) uint64{
		"sequential":   func(i int) uint64 { return uint64(i) },
		"stride 1<<10": func(i int) uint64 { return uint64(i) << 10 },
		"stride 1<<20": func(i int) uint64 { return uint64(i) << 20 },
		"stride 1<<32": func(i int) uint64 { return uint64(i) << 32 },
		"high bits":    func(i int) uint64 { return uint64(i) << 54 },
		"negative":     func(i int) uint64 { return uint64(-i - 1) },
	}
	for name, key := range shapes {
		var m64 Map[uint64, int]
		var mi Map[int, int]
		var mi64 Map[int64, int]
		m64.Reset(n)
		mi.Reset(n)
		mi64.Reset(n)
		for i := range n {
			m64.Set(key(i), i)
			mi.Set(int(key(i)), i)
			mi64.Set(int64(key(i)), i)
		}
		spread(t, "uint64 "+name, longestProbe(&m64))
		spread(t, "int "+name, longestProbe(&mi))
		spread(t, "int64 "+name, longestProbe(&mi64))
		if key(n-1) <= math.MaxUint32 || name == "negative" {
			var m32 Map[uint32, int]
			m32.Reset(n)
			for i := range n {
				m32.Set(uint32(key(i)), i)
			}
			if m32.Len() == n {
				spread(t, "uint32 "+name, longestProbe(&m32))
			}
		}
	}
}

// mapAllocated is the bytes and objects allocated with a method of a Map on
// the stack while f runs, read from a memory profile that records every
// allocation, so nothing else the process allocates is counted.
func mapAllocated(t *testing.T, f func()) (bytes, objects int64) {
	t.Helper()
	defer func(rate int) { runtime.MemProfileRate = rate }(runtime.MemProfileRate)
	runtime.MemProfileRate = 1
	before, beforeObjects := mapProfile()
	f()
	after, afterObjects := mapProfile()
	return after - before, afterObjects - beforeObjects
}

// mapProfile sums the memory profile's allocations from a Map method.
func mapProfile() (bytes, objects int64) {
	// A record counts an allocation once a collection after it completes.
	runtime.GC()
	runtime.GC()
	var records []runtime.MemProfileRecord
	for {
		n, ok := runtime.MemProfile(records, true)
		if ok {
			records = records[:n]
			break
		}
		records = make([]runtime.MemProfileRecord, n+64)
	}
	for _, r := range records {
		frames := runtime.CallersFrames(r.Stack())
		for {
			f, more := frames.Next()
			if strings.HasPrefix(f.Function, "github.com/theconsensuslabs/noalloc/bounded.(*Map[") {
				bytes += r.AllocBytes
				objects += r.AllocObjects
				break
			}
			if !more {
				break
			}
		}
	}
	return bytes, objects
}

// mapShape is what a run of mapAllocationsAreSeedFree saw: the bytes and
// objects its Map methods allocated, and how many groups the Map had after
// each step.
type mapShape struct {
	bytes, objects int64
	groups         []int
}

// mapAllocationsAreSeedFree resets a Map for n entries under many hash
// seeds, then sets and deletes the same keys in the same order, growing
// through classes past n, and fails unless every seed allocates the same
// bytes and objects and holds the same number of groups after every step.
func mapAllocationsAreSeedFree[K comparable](t *testing.T, n int, key func(i int) K) {
	t.Helper()
	const seeds = 24
	rng := rand.New(rand.NewPCG(5, 6))
	ops := make([]int, 6*n)
	for i := range ops {
		// Mostly sets, so the Map fills, grows, and fills again; a key
		// below zero is a delete.
		if ops[i] = rng.IntN(4 * n); rng.IntN(4) == 0 {
			ops[i] = -1 - ops[i]
		}
	}
	var first mapShape
	for seed := range seeds {
		pools := []*MapPool[K, int]{NewMapPool[K, int](2*n, 1), NewMapPool[K, int](8*n, 1)}
		var r Region
		r.Reset(1 << 30)
		var m Map[K, int]
		var shape mapShape
		shape.bytes, shape.objects = mapAllocated(t, func() {
			m.Reset(n)
			m.Grow(&r, NewMapClasses(pools...))
			shape.groups = append(shape.groups, len(m.groups))
			for i, op := range ops {
				if op < 0 {
					m.Delete(key(-1 - op))
				} else {
					m.Set(key(op), i)
				}
				shape.groups = append(shape.groups, len(m.groups))
			}
		})
		r.Release()
		if seed == 0 {
			first = shape
			continue
		}
		if shape.bytes != first.bytes || shape.objects != first.objects {
			t.Fatalf("seed %d: a Map allocated %d bytes in %d objects, seed 0 %d bytes in %d",
				seed, shape.bytes, shape.objects, first.bytes, first.objects)
		}
		if !slices.Equal(shape.groups, first.groups) {
			i := 0
			for shape.groups[i] == first.groups[i] {
				i++
			}
			t.Fatalf("seed %d: %d groups after step %d, seed 0 %d", seed, shape.groups[i], i, first.groups[i])
		}
	}
	if first.bytes == 0 || slices.Max(first.groups) == first.groups[0] {
		t.Fatalf("the Map allocated %d bytes and never grew past %d groups", first.bytes, first.groups[0])
	}
}

// TestMapAllocatesTheSameUnderEverySeed checks, for every way a key is
// hashed, that what a Map allocates and how many groups it holds depend only
// on the entries it was reset for and what was set, never on its hash seed.
func TestMapAllocatesTheSameUnderEverySeed(t *testing.T) {
	for _, n := range []int{7, 100, 1000} {
		t.Run("uint64/n="+strconv.Itoa(n), func(t *testing.T) {
			mapAllocationsAreSeedFree(t, n, func(i int) uint64 { return uint64(i) << 20 })
		})
		t.Run("string/n="+strconv.Itoa(n), func(t *testing.T) {
			mapAllocationsAreSeedFree(t, n, strconv.Itoa)
		})
		t.Run("struct/n="+strconv.Itoa(n), func(t *testing.T) {
			mapAllocationsAreSeedFree(t, n, func(i int) pair { return pair{i, "k"} })
		})
	}
}

// checkMapInvariants fails unless m's groups agree with what it holds: Len
// is the number of full entries in groups of the current generation, every
// such entry is found where it is, and each group's passed count is the
// number of keys whose probe sequence passes it.
func checkMapInvariants[K comparable, V any](t *testing.T, m *Map[K, V], step int) {
	t.Helper()
	if len(m.groups) == 0 {
		return
	}
	passed := make([]uint32, len(m.groups))
	n := 0
	mask := len(m.groups) - 1
	for gi := range m.groups {
		g := &m.groups[gi]
		if g.gen != m.gen {
			continue
		}
		for full := matchFull(g.ctrl); full != 0; full &= full - 1 {
			n++
			s := slotAt(full)
			k := g.entries[s].key
			h := m.hash(k)
			if fe, _ := m.find(k); fe != &g.entries[s] {
				t.Fatalf("step %d: the key in group %d entry %d is found at %p, not %p", step, gi, s, fe, &g.entries[s])
			} else {
				steps := stepsTo(m, h, gi)
				pi, tag := m.split(h)
				if byte(g.ctrl>>(8*s)) != tag {
					t.Fatalf("step %d: group %d entry %d has control byte %#x, its key's tag %#x", step, gi, s, byte(g.ctrl>>(8*s)), tag)
				}
				for step := range steps {
					passed[pi]++
					pi = (pi + step + 1) & mask
				}
			}
		}
	}
	if n != m.n {
		t.Fatalf("step %d: %d full entries, Len %d", step, n, m.n)
	}
	for gi := range m.groups {
		if g := &m.groups[gi]; g.gen == m.gen && g.passed != passed[gi] {
			t.Fatalf("step %d: group %d counts %d keys passing it, %d do", step, gi, g.passed, passed[gi])
		}
	}
}

// mapOpsMatchGoMap runs random sets, gets, deletes, clears, drops, and
// ranges over a Map holding up to limit keys of key(i) for i below keys,
// against a Go map held to the same limit, checking every answer and
// checkMapInvariants after every step. With wrap, the Map's generation
// jumps from 1 to near where it wraps and clears are frequent; with grow, the Map
// starts at limit and gets classes partway through, to grow into.
func mapOpsMatchGoMap[K comparable](t *testing.T, limit, keys int, wrap, grow bool, key func(i int) K) {
	t.Helper()
	mapOpsMatchGoMapWith(t, limit, keys, wrap, grow, key, func(i int) int { return i })
}

// mapOpsMatchGoMapWith is mapOpsMatchGoMap with the value set at step i
// val(i).
func mapOpsMatchGoMapWith[K, V comparable](t *testing.T, limit, keys int, wrap, grow bool, key func(i int) K, val func(i int) V) {
	t.Helper()
	rng := rand.New(rand.NewPCG(uint64(limit), uint64(keys)))
	var m Map[K, V]
	m.Reset(limit)
	var r Region
	r.Reset(1 << 30)
	defer r.Release()
	growAt := -1
	if grow {
		growAt = 500
	}
	model, full := map[K]V{}, false
	clearEvery := 400
	if wrap {
		clearEvery = 40
	}
	for step := range 4000 {
		if wrap && step == 100 {
			// As if all but the last few generations passed since the
			// groups were written in generation 1, which they must not read
			// as after the wrap.
			m.gen, m.n, m.full = math.MaxUint32-2, 0, false
			clear(model)
			full = false
		}
		if step == growAt {
			m.Grow(&r, NewMapClasses(NewMapPool[K, V](2*limit+7, 1), NewMapPool[K, V](4*limit+14, 1)))
			limit = groupsFor(4*limit+14) * groupLoad
		}
		k := key(rng.IntN(keys))
		switch op := rng.IntN(clearEvery); {
		case op < clearEvery*5/10:
			_, had := model[k]
			fits := had || len(model) < limit
			if got := m.TrySet(k, val(step)); got != fits {
				t.Fatalf("step %d: Set(%v) = %v, want %v with %d of %d", step, k, got, fits, len(model), limit)
			}
			if fits {
				model[k] = val(step)
			} else {
				full = true
			}
		case op < clearEvery*8/10:
			delete(model, k)
			m.Delete(k)
		case op < clearEvery-2:
			want, wantOK := model[k]
			if got, ok := m.Get(k); ok != wantOK || got != want {
				t.Fatalf("step %d: Get(%v) = %v, %v; want %v, %v", step, k, got, ok, want, wantOK)
			}
		case op == clearEvery-2 || wrap && op == clearEvery-1:
			// Before the wrap, the Map stays in generation 1; and since a
			// Drop zeroes every group, the wrap runs on Clear alone.
			if wrap && step < 100 {
				break
			}
			m.Clear()
			clear(model)
			full = false
		default:
			m.Drop()
			clear(model)
			full = false
		}
		if m.Len() != len(model) || m.Full() != full {
			t.Fatalf("step %d: Len %d Full %v, want %d %v", step, m.Len(), m.Full(), len(model), full)
		}
		if all := maps.Collect(m.All()); !maps.Equal(all, model) {
			t.Fatalf("step %d: All yields %d entries, the model holds %d", step, len(all), len(model))
		}
		checkMapInvariants(t, &m, step)
	}
	if wrap && m.gen > 1<<20 {
		t.Fatalf("the generation never wrapped: %d", m.gen)
	}
}

// TestMapOpsMatchAGoMapForEveryKeyKind runs every operation of a Map, for
// every way a key is hashed (each integer width, pointers, strings, and
// maphash for floats, structs, arrays, and interfaces), at sizes from one
// group to many, across a generation wrap and a grow partway through,
// against a Go map.
func TestMapOpsMatchAGoMapForEveryKeyKind(t *testing.T) {
	ptrs := make([]int, 64)
	type arr [2]int32
	kinds := map[string]func(t *testing.T, limit, keys int, wrap, grow bool){
		"uint8": func(t *testing.T, limit, keys int, wrap, grow bool) {
			mapOpsMatchGoMap(t, min(limit, 200), min(keys, 256), wrap, grow, func(i int) uint8 { return uint8(i) })
		},
		"int16": func(t *testing.T, limit, keys int, wrap, grow bool) {
			mapOpsMatchGoMap(t, limit, keys, wrap, grow, func(i int) int16 { return int16(-i) })
		},
		"uint32": func(t *testing.T, limit, keys int, wrap, grow bool) {
			mapOpsMatchGoMap(t, limit, keys, wrap, grow, func(i int) uint32 { return uint32(i) << 24 })
		},
		"int": func(t *testing.T, limit, keys int, wrap, grow bool) {
			mapOpsMatchGoMap(t, limit, keys, wrap, grow, func(i int) int { return i << 40 })
		},
		"uintptr": func(t *testing.T, limit, keys int, wrap, grow bool) {
			mapOpsMatchGoMap(t, limit, keys, wrap, grow, func(i int) uintptr { return uintptr(i) * 4096 })
		},
		"pointer": func(t *testing.T, limit, keys int, wrap, grow bool) {
			mapOpsMatchGoMap(t, min(limit, 50), min(keys, len(ptrs)), wrap, grow, func(i int) *int { return &ptrs[i] })
		},
		"string": func(t *testing.T, limit, keys int, wrap, grow bool) {
			mapOpsMatchGoMap(t, limit, keys, wrap, grow, strconv.Itoa)
		},
		"float64": func(t *testing.T, limit, keys int, wrap, grow bool) {
			// Zero and negative zero, from 0 and 1, are one key.
			mapOpsMatchGoMap(t, limit, keys, wrap, grow, func(i int) float64 {
				return math.Copysign(float64(i/2), float64(1-2*(i%2)))
			})
		},
		"struct": func(t *testing.T, limit, keys int, wrap, grow bool) {
			mapOpsMatchGoMap(t, limit, keys, wrap, grow, func(i int) pair { return pair{i % 7, strconv.Itoa(i / 7)} })
		},
		"array": func(t *testing.T, limit, keys int, wrap, grow bool) {
			mapOpsMatchGoMap(t, limit, keys, wrap, grow, func(i int) arr { return arr{int32(i), int32(i >> 3)} })
		},
		"zero-size key": func(t *testing.T, limit, keys int, wrap, grow bool) {
			mapOpsMatchGoMap(t, limit, keys, wrap, grow, func(int) struct{} { return struct{}{} })
		},
		"zero-size value": func(t *testing.T, limit, keys int, wrap, grow bool) {
			mapOpsMatchGoMapWith(t, limit, keys, wrap, grow, func(i int) int { return i }, func(int) struct{} { return struct{}{} })
		},
		"zero-size key and value": func(t *testing.T, limit, keys int, wrap, grow bool) {
			mapOpsMatchGoMapWith(t, limit, keys, wrap, grow, func(int) struct{} { return struct{}{} }, func(int) struct{} { return struct{}{} })
		},
		"interface": func(t *testing.T, limit, keys int, wrap, grow bool) {
			mapOpsMatchGoMap(t, limit, keys, wrap, grow, func(i int) any {
				if i%2 == 0 {
					return i
				}
				return strconv.Itoa(i)
			})
		},
	}
	for name, run := range kinds {
		for _, limit := range []int{1, 7, 8, 50, 300} {
			for _, wrap := range []bool{false, true} {
				for _, grow := range []bool{false, true} {
					t.Run(fmt.Sprintf("%s/limit=%d/wrap=%v/grow=%v", name, limit, wrap, grow), func(t *testing.T) {
						keys := 3*limit + 2
						if grow {
							// Past what the last class holds.
							keys = 12*limit + 20
						}
						run(t, limit, keys, wrap, grow)
					})
				}
			}
		}
	}
}
