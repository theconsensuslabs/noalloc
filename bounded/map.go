package bounded

import (
	"encoding/binary"
	"hash/maphash"
	"iter"
	"math"
	"math/bits"
	"math/rand/v2"
	"reflect"
	"unsafe"
)

// A Map holds at most a fixed number of entries in memory set aside once. A
// new key that does not fit is not added, and leaves the Map full until it
// is cleared or reset.
//
// It is a Swiss table, the design of Abseil's flat_hash_map
// (https://abseil.io/about/design/swisstables): entries sit in groups of
// eight, each with a control word of one byte per entry holding seven bits
// of the key's hash, so one lookup compares eight bytes at once and a key
// only where its byte matches. The groups, the arm64 byte match, and the
// triangular probe sequence follow Go's runtime map
// (internal/runtime/maps). A key goes in the first group along its probe
// sequence with an empty entry, and each full group it passes counts it, as
// Folly's F14 does
// (https://github.com/facebook/folly/blob/main/folly/container/F14.md): a
// lookup stops at the first group no key passed, and a deletion lowers the
// counts along its key's path, so no deleted entry is left as a marker.
// Each group remembers the generation that wrote it, so Clear is constant
// time.
//
// What a Map allocates depends only on how many entries it is reset for,
// never on its keys or its hash seed.
//
//noalloc:fixed
type Map[K comparable, V any] struct {
	groups []group[K, V]
	seed   maphash.Seed
	// s0 and s1 seed the hash of integer and pointer keys.
	s0, s1 uint64
	kind   keyKind
	n      int
	limit  int
	gen    uint32
	full   bool
	// r and c are where a Map that fills borrows larger groups, set by Grow,
	// and p the pool its groups are from, nil while they are its own.
	r *Region
	c *MapClasses[K, V]
	p *MapPool[K, V]
}

// groupSlots is how many entries a group holds, and groupLoad the most a
// Map fills each on average: a Map of g groups holds up to g*groupLoad.
const (
	groupSlots = 8
	groupLoad  = 7
)

type group[K comparable, V any] struct {
	// ctrl holds a byte for each entry, low byte first: 0 when it is empty,
	// and 0x80 with the low seven bits of its key's hash when it is full.
	ctrl uint64
	// gen is the generation of the Map that wrote the group; under any other
	// the group reads as empty.
	gen uint32
	// passed is how many keys were placed beyond this group along their
	// probe sequence because it was full.
	passed  uint32
	entries [groupSlots]entry[K, V]
}

type entry[K comparable, V any] struct {
	key K
	val V
}

// keyKind is how a Map hashes its keys.
type keyKind uint8

const (
	// hashComparable hashes keys with maphash.Comparable.
	hashComparable keyKind = iota
	// hashBits hashes the bits of an integer or a pointer, which equal keys
	// share and unequal keys do not.
	hashBits
	// hashString hashes a string's bytes.
	hashString
)

func kindOf[K comparable]() keyKind {
	switch reflect.TypeFor[K]().Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64, reflect.Uint, reflect.Uint8,
		reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr, reflect.Pointer, reflect.UnsafePointer,
		reflect.Chan:
		return hashBits
	case reflect.String:
		return hashString
	}
	return hashComparable
}

const (
	lsb = 0x0101010101010101
	msb = 0x8080808080808080
)

// matchTag is the high bit of each byte of ctrl that equals tag.
func matchTag(ctrl uint64, tag uint8) uint64 { return matchTags(ctrl, lsb*uint64(tag)) }

// matchTags is the high bit of each byte of ctrl equal to the same byte of
// tags. It is the arm64 match of Go's runtime map, in ctrlGroupMatchH2 in
// internal/runtime/maps/group.go, which unlike its portable match has no
// false positives. It is from Go:
//
// Copyright 2024 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the GO_LICENSE file.
func matchTags(ctrl, tags uint64) uint64 {
	// v is 0xff in exactly the bytes that match. Adding one to a byte's low
	// seven bits carries into its high bit only when they are all set, and
	// never into the next byte.
	v := ^(ctrl ^ tags)
	return (v&^msb + lsb) & v & msb
}

// matchEmpty is the high bit of each empty byte of ctrl.
func matchEmpty(ctrl uint64) uint64 { return ^ctrl & msb }

// matchFull is the high bit of each full byte of ctrl.
func matchFull(ctrl uint64) uint64 { return ctrl & msb }

// slotAt is the entry the lowest bit of a match names.
func slotAt(match uint64) int { return bits.TrailingZeros64(match) >> 3 & (groupSlots - 1) }

// Reset gives the Map room for n entries, emptied.
//
//noalloc:root
func (m *Map[K, V]) Reset(n int) {
	//noalloc:exempt setup: the groups the Map holds its entries in, set aside once.
	*m = Map[K, V]{groups: make([]group[K, V], groupsFor(n)), limit: n, gen: 1}
	m.seedHash()
}

// seedHash gives the Map a new random hash seed.
func (m *Map[K, V]) seedHash() {
	m.kind = kindOf[K]()
	m.seed, m.s0, m.s1 = maphash.MakeSeed(), rand.Uint64(), rand.Uint64()
}

// A MapPool is the groups of Maps that borrow them through a Region, and
// MapClasses MapPools of increasing size a Map moves up through as it fills.
type (
	MapPool[K comparable, V any]    = Pool[group[K, V]]
	MapClasses[K comparable, V any] = Classes[group[K, V]]
)

// NewMapClasses makes MapClasses of pools, which must hold Maps of
// increasing size.
func NewMapClasses[K comparable, V any](pools ...*MapPool[K, V]) *MapClasses[K, V] {
	return NewClasses(pools...)
}

// Grow lets the Map, each time it fills, move to the groups of the next of
// c's classes it can borrow for r, giving back the groups it moved from.
// Groups it was given are left as they are.
//
//noalloc:root
func (m *Map[K, V]) Grow(r *Region, c *MapClasses[K, V]) { m.r, m.c = r, c }

// grow moves the Map's entries to larger groups, as Grow describes, and
// reports whether it did.
func (m *Map[K, V]) grow() bool {
	if m.c == nil {
		return false
	}
	groups, p := m.c.grow(m.r, len(m.groups), groupsFor(m.n+1))
	if groups == nil {
		return false
	}
	clear(groups)
	old, oldP, oldGen := m.groups, m.p, m.gen
	m.groups, m.p, m.limit, m.gen, m.n = groups, p, len(groups)*groupLoad, 1, 0
	if m.seed == (maphash.Seed{}) {
		m.seedHash()
	}
	for i := range old {
		g := &old[i]
		if g.gen != oldGen {
			continue
		}
		for full := matchFull(g.ctrl); full != 0; full &= full - 1 {
			e := &g.entries[slotAt(full)]
			m.insert(m.hash(e.key), e.key, e.val)
		}
	}
	if oldP != nil {
		GiveBack(m.r, oldP, old)
	}
	return true
}

// NewMapPool sets aside count Maps' groups, each Map holding up to entries.
func NewMapPool[K comparable, V any](entries, count int) *MapPool[K, V] {
	return NewPool[group[K, V]](groupsFor(entries), count)
}

// groupsFor is how many groups a Map of n entries holds: the least power of
// two that holds n at groupLoad entries a group. It never overflows, so a
// size too large to allocate makes make panic.
func groupsFor(n int) int {
	if n <= groupLoad {
		return 1
	}
	return 1 << bits.Len(uint((n-1)/groupLoad))
}

// ResetFrom gives the Map a chunk of p's groups, borrowed for r, emptied,
// and reports whether r could borrow one. A Map that could not holds
// nothing, as a Map never reset does. It holds at least the entries p was
// made for.
//
//noalloc:root
func (m *Map[K, V]) ResetFrom(r *Region, p *MapPool[K, V]) bool {
	groups := Take(r, p)
	clear(groups)
	*m = Map[K, V]{groups: groups, limit: len(groups) * groupLoad, gen: 1}
	m.seedHash()
	if groups != nil {
		m.r, m.p = r, p
	}
	return groups != nil
}

// hash is k's hash under the Map's seed.
func (m *Map[K, V]) hash(k K) uint64 {
	switch m.kind {
	case hashBits:
		return bitsHash(k, m.s0, m.s1)
	case hashString:
		return wyhash(asString(k), m.s0, m.s1)
	}
	return maphash.Comparable(m.seed, k)
}

// bitsHash is the hash of an integer or pointer k's bits under the seeds s0
// and s1: two rounds of the folded 128-bit multiply of Wang Yi's wyhash
// (https://github.com/wangyi-fudan/wyhash), so the group and tag bits depend
// on every bit of the key and the seeds.
func bitsHash[K comparable](k K, s0, s1 uint64) uint64 {
	// kindOf gives hashBits only to keys of at most 8 bytes. The test is
	// constant for each key type, so wider keys compile to no hash here.
	var x uint64
	if unsafe.Sizeof(k) <= unsafe.Sizeof(x) {
		*(*K)(unsafe.Pointer(&x)) = k
	}
	return mix(mix(x^s0, bits.RotateLeft64(x, 32)^s1)^s0, 0x9e3779b97f4a7c15)
}

// split is the group a hash's probe sequence starts at and the tag its key's
// control byte holds.
func (m *Map[K, V]) split(h uint64) (int, uint8) {
	return int(h>>7) & (len(m.groups) - 1), uint8(h&0x7f) | 0x80
}

// groupAt is the Map's group i, which must be one of its groups. It skips
// the bounds check of indexing m.groups, which costs a lookup up to three
// instructions.
func (m *Map[K, V]) groupAt(i int) *group[K, V] {
	return (*group[K, V])(unsafe.Add(unsafe.Pointer(unsafe.SliceData(m.groups)), uintptr(i)*unsafe.Sizeof(group[K, V]{})))
}

// find is the entry holding k, nil if none does, and k's hash, zero if the
// Map has no groups.
func (m *Map[K, V]) find(k K) (_ *entry[K, V], h uint64) {
	if len(m.groups) == 0 {
		return nil, 0
	}
	// The hash is computed here, not by calling hash, which is too large to
	// inline: a lookup then costs one call.
	switch m.kind {
	case hashBits:
		h = bitsHash(k, m.s0, m.s1)
	case hashString:
		h = wyhash(asString(k), m.s0, m.s1)
	default:
		h = maphash.Comparable(m.seed, k)
	}
	gen, mask := m.gen, len(m.groups)-1
	gi, tags := int(h>>7)&mask, lsb*uint64(uint8(h&0x7f)|0x80)
	for step := 0; step <= mask; step++ {
		g := m.groupAt(gi)
		if g.gen != gen {
			break
		}
		for match := matchTags(g.ctrl, tags); match != 0; match &= match - 1 {
			if e := &g.entries[slotAt(match)]; e.key == k {
				return e, h
			}
		}
		if g.passed == 0 {
			break
		}
		gi = (gi + step + 1) & mask
	}
	return nil, h
}

// insert puts k, which the Map does not hold, in the first group along its
// probe sequence with an empty entry, counting it in each full group it
// passes. The Map holds fewer entries than it has, so there is one.
func (m *Map[K, V]) insert(h uint64, k K, v V) {
	gi, tag := m.split(h)
	mask := len(m.groups) - 1
	for step := 0; ; step++ {
		g := &m.groups[gi]
		if g.gen != m.gen {
			g.ctrl, g.gen, g.passed = 0, m.gen, 0
		}
		if empty := matchEmpty(g.ctrl); empty != 0 {
			s := slotAt(empty)
			g.ctrl |= uint64(tag) << (8 * s)
			g.entries[s] = entry[K, V]{key: k, val: v}
			m.n++
			return
		}
		g.passed++
		gi = (gi + step + 1) & mask
	}
}

// Get is the value k holds, and whether it holds one.
//
//noalloc:root
func (m *Map[K, V]) Get(k K) (v V, ok bool) {
	if e, _ := m.find(k); e != nil {
		v, ok = e.val, true
	}
	return
}

// Set makes k hold v, and reports whether it fit: a key the Map holds always
// does, and a new one does while the Map holds fewer entries than it was
// reset for. A Map never reset holds nothing. Built with -tags
// boundedstrict, a key that does not fit panics, so a bound too small fails
// the test that reaches it; a Map meant to drop keys when full uses TrySet.
//
//noalloc:root
func (m *Map[K, V]) Set(k K, v V) bool {
	if m.TrySet(k, v) {
		return true
	}
	if strictSet {
		panic("bounded: Set of a key that does not fit in a full Map; use TrySet where a full Map may drop keys")
	}
	return false
}

// TrySet is Set for a caller that handles a key that does not fit: it never
// panics.
//
//noalloc:root
func (m *Map[K, V]) TrySet(k K, v V) bool {
	if len(m.groups) == 0 && !m.grow() {
		m.full = true
		return false
	}
	e, h := m.find(k)
	if e != nil {
		e.val = v
		return true
	}
	if m.n >= m.limit && !m.grow() {
		m.full = true
		return false
	}
	m.insert(h, k, v)
	return true
}

// Delete removes k, if the Map holds it.
//
//noalloc:root
func (m *Map[K, V]) Delete(k K) {
	if m.n == 0 {
		return
	}
	e, h := m.find(k)
	if e == nil {
		return
	}
	*e = entry[K, V]{}
	m.n--
	// Lower the count of each group k passed on the way to the group
	// holding e, then empty e's control byte: the full byte there with k's
	// tag whose entry is e, since entries of no size share an address.
	at := int((uintptr(unsafe.Pointer(e)) - uintptr(unsafe.Pointer(unsafe.SliceData(m.groups)))) / unsafe.Sizeof(m.groups[0]))
	gi, tag := m.split(h)
	mask := len(m.groups) - 1
	for step := 0; gi != at; step++ {
		m.groups[gi].passed--
		gi = (gi + step + 1) & mask
	}
	g := &m.groups[at]
	for match := matchTag(g.ctrl, tag); match != 0; match &= match - 1 {
		if s := slotAt(match); &g.entries[s] == e {
			g.ctrl &^= 0xff << (8 * s)
			return
		}
	}
}

// Len is how many entries the Map holds.
//
//noalloc:root
func (m *Map[K, V]) Len() int { return m.n }

// Limit is how many entries the Map was reset for.
//
//noalloc:root
func (m *Map[K, V]) Limit() int { return m.limit }

// Full reports whether a new key did not fit since the Map was last
// reset or cleared.
//
//noalloc:root
func (m *Map[K, V]) Full() bool { return m.full }

// Clear empties the Map for the next user of its memory.
//
//noalloc:root
func (m *Map[K, V]) Clear() {
	m.n, m.full = 0, false
	if m.gen++; m.gen == math.MaxUint32 {
		// A group written so many generations ago would read as current.
		clear(m.groups)
		m.gen = 1
	}
}

// Drop empties the Map as Clear does and zeroes its groups, so nothing it
// held stays reachable through it.
//
//noalloc:root
func (m *Map[K, V]) Drop() {
	clear(m.groups)
	m.n, m.full = 0, false
}

// All yields each entry, in no particular order. The Map must not change
// while it does.
//
//noalloc:root
func (m *Map[K, V]) All() iter.Seq2[K, V] {
	return func(yield func(K, V) bool) {
		for i := range m.groups {
			g := &m.groups[i]
			if g.gen != m.gen {
				continue
			}
			for full := matchFull(g.ctrl); full != 0; full &= full - 1 {
				if e := &g.entries[slotAt(full)]; !yield(e.key, e.val) {
					return
				}
			}
		}
	}
}

// wyhash is the hash of s's bytes under the seeds s0 and s1. It adapts
// memhashFallback in Go's runtime/hash64.go, which is Wang Yi's wyhash
// (https://github.com/wangyi-fudan/wyhash), from Go:
//
// Copyright 2014 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the GO_LICENSE file.
func wyhash(s string, s0, s1 uint64) uint64 {
	n := len(s)
	p := unsafe.Pointer(unsafe.StringData(s))
	seed := s0
	var a, b uint64
	switch {
	case n > 32:
		l := n
		for ; l > 16; l -= 16 {
			seed = mix(read8(p)^s1, read8(unsafe.Add(p, 8))^seed)
			p = unsafe.Add(p, 16)
		}
		a, b = read8(unsafe.Add(p, l-16)), read8(unsafe.Add(p, l-8))
	case n > 16:
		// The loop above, run once, without the loop's cost of eight
		// instructions a hash.
		seed = mix(read8(p)^s1, read8(unsafe.Add(p, 8))^seed)
		a, b = read8(unsafe.Add(p, n-16)), read8(unsafe.Add(p, n-8))
	case n >= 8:
		a, b = read8(p), read8(unsafe.Add(p, n-8))
	case n >= 4:
		a, b = uint64(read4(p)), uint64(read4(unsafe.Add(p, n-4)))
	case n > 0:
		a = uint64(*(*byte)(p))<<16 | uint64(*(*byte)(unsafe.Add(p, n>>1)))<<8 | uint64(*(*byte)(unsafe.Add(p, n-1)))
	default:
		return mix(seed, s1)
	}
	return mix(0xa0761d6478bd642f^uint64(n), mix(a^s1, b^seed))
}

// mix folds the 128-bit product of a and b to 64 bits.
func mix(a, b uint64) uint64 {
	hi, lo := bits.Mul64(a, b)
	return hi ^ lo
}

func read4(p unsafe.Pointer) uint32 { return binary.LittleEndian.Uint32((*[4]byte)(p)[:]) }

func read8(p unsafe.Pointer) uint64 { return binary.LittleEndian.Uint64((*[8]byte)(p)[:]) }

// asString is k as a string, which it must be.
func asString[K comparable](k K) string { return *(*string)(unsafe.Pointer(&k)) }
