// Copies of runtime internals, checked against go1.27's runtime/mprof.go,
// internal/profilerecord, and runtime/malloc.go. A layout that drifts from
// the runtime's makes readMemProfile write past its records and corrupt the
// heap with no error, so the file builds only on the toolchains it was
// checked on; runtime_unverified.go stops every other one at compile time.

//go:build go1.27 && !go1.28

package alloctest

import _ "unsafe" // for go:linkname

// MaxEstimateRate is the largest mean sampling interval the runtime keeps:
// fastexprand in runtime/malloc.go samples at most this far apart whatever
// MemProfileRate says, so a larger rate would weight each sample wrongly.
const MaxEstimateRate = 0x7000000

// memRecord has the layout of the runtime's internal/profilerecord
// MemProfileRecord, which carries the whole stack the runtime recorded, where
// runtime.MemProfile keeps only its first 32 frames.
type memRecord struct {
	ObjectSize                int64
	AllocObjects, FreeObjects int64
	Stack                     []uintptr
}

// readMemProfile is what runtime/pprof reads the allocation profile with. It
// fills p and reports true when p has room for every record, and otherwise
// reports how many there are. Each record's Stack is the runtime's own copy,
// which it never frees or moves.
//
//go:linkname readMemProfile runtime.pprof_memProfileInternal
func readMemProfile(p []memRecord, inuseZero bool) (n int, ok bool)
