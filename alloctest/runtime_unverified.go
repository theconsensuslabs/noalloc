// On a toolchain runtime_go127.go was not checked on, the package stops at
// compile time with one error saying what to check, rather than building
// with copies of runtime internals that may no longer match. Every module
// whose tests import alloctest stops with it until the copies are checked
// and the constraint widened.

//go:build !go1.27 || go1.28

package alloctest

var _ int = "alloctest: memRecord, readMemProfile, and MaxEstimateRate are checked only on go1.27; compare them with this toolchain's internal/profilerecord, runtime/mprof.go, and runtime/malloc.go, then widen the build constraint in runtime_go127.go"

// The names runtime_go127.go declares, so the error above is the only one.

const MaxEstimateRate = 0x7000000

type memRecord struct {
	ObjectSize                int64
	AllocObjects, FreeObjects int64
	Stack                     []uintptr
}

func readMemProfile(p []memRecord, inuseZero bool) (n int, ok bool) { panic("unreachable") }
