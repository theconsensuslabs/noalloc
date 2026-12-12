// Package inlroots has roots of every kind that allocate, or do not, through
// calls the compiler inlines and through composite literals in closures.
package inlroots

import "example.com/inldep"

type entry struct {
	l *inldep.Limiter
	n int
}

var m inldep.Map[int, *entry]

var sinkR *inldep.Reservation

var sinkI *int

//noalloc:root
func FuncReserve(n int) *inldep.Reservation { return inldep.Reserve(n) }

//noalloc:root
func FuncNew(n int) *inldep.Limiter { return inldep.NewLimiter(n) }

//noalloc:root
func FuncReserveInCompute(n int) {
	m.Compute(n, func(old *entry, loaded bool) *entry { sinkR = inldep.Reserve(n); return old })
}

//noalloc:root
func FuncEntryInCompute(n int) {
	m.Compute(n, func(old *entry, loaded bool) *entry { return &entry{l: inldep.NewLimiter(n)} })
}

//noalloc:root
func FuncEntry() *entry { return &entry{} }

//noalloc:root
func FuncEntryOfLocalInCompute(n int) {
	m.Compute(n, func(old *entry, loaded bool) *entry { e := &entry{n: inldep.Reserve(n).Get()}; return e })
}

//noalloc:root
func FuncLocalInCompute(n int) {
	m.Compute(n, func(old *entry, loaded bool) *entry { _ = inldep.Reserve(n).Get(); return old })
}

//noalloc:root
func FuncCleanCompute(n int) {
	m.Compute(n, func(old *entry, loaded bool) *entry { return old })
}

//noalloc:root
func FuncDyn(n int) {
	f := func() {}
	if n > 0 {
		f = func() { sinkR = nil }
	}
	f()
}

//noalloc:root
func FuncBoxInCompute(n int) {
	m.Compute(n, func(old *entry, loaded bool) *entry { sinkI = inldep.Box(n); return old })
}

//noalloc:root
func FuncBoxKeptInCompute(n int) {
	m.Compute(n, func(old *entry, loaded bool) *entry { old.n = *inldep.Box(n); return old })
}

//noalloc:root
func FuncEntryOfBoxInCompute(n int) {
	m.Compute(n, func(old *entry, loaded bool) *entry { e := &entry{n: *inldep.Box(n)}; return e })
}

//noalloc:root
func FuncLiteralBesideCallInCompute(n int) {
	m.Compute(n, func(old *entry, loaded bool) *entry { inldep.Keep(map[string]any{"n": n}); return old })
}

//noalloc:root
func FuncDirectClean(n int) int { return inldep.Wrap(n).Get() }

//noalloc:root
func FuncDirectEscapes(n int) { sinkR = inldep.Wrap(n) }

// Exported has the same roots as methods of an exported type.
type Exported struct{}

//noalloc:root
func (Exported) MethodReserve(n int) *inldep.Reservation { return inldep.Reserve(n) }

//noalloc:root
func (Exported) MethodNew(n int) *inldep.Limiter { return inldep.NewLimiter(n) }

//noalloc:root
func (Exported) MethodReserveInCompute(n int) {
	m.Compute(n, func(old *entry, loaded bool) *entry { sinkR = inldep.Reserve(n); return old })
}

//noalloc:root
func (Exported) MethodEntryInCompute(n int) {
	m.Compute(n, func(old *entry, loaded bool) *entry { return &entry{l: inldep.NewLimiter(n)} })
}

//noalloc:root
func (Exported) MethodEntry() *entry { return &entry{} }

//noalloc:root
func (Exported) MethodEntryOfLocalInCompute(n int) {
	m.Compute(n, func(old *entry, loaded bool) *entry { e := &entry{n: inldep.Reserve(n).Get()}; return e })
}

//noalloc:root
func (Exported) MethodLocalInCompute(n int) {
	m.Compute(n, func(old *entry, loaded bool) *entry { _ = inldep.Reserve(n).Get(); return old })
}

//noalloc:root
func (Exported) MethodCleanCompute(n int) {
	m.Compute(n, func(old *entry, loaded bool) *entry { return old })
}

//noalloc:root
func (Exported) MethodDyn(n int) {
	f := func() {}
	if n > 0 {
		f = func() { sinkR = nil }
	}
	f()
}

//noalloc:root
func (Exported) MethodBoxInCompute(n int) {
	m.Compute(n, func(old *entry, loaded bool) *entry { sinkI = inldep.Box(n); return old })
}

//noalloc:root
func (Exported) MethodBoxKeptInCompute(n int) {
	m.Compute(n, func(old *entry, loaded bool) *entry { old.n = *inldep.Box(n); return old })
}

//noalloc:root
func (Exported) MethodEntryOfBoxInCompute(n int) {
	m.Compute(n, func(old *entry, loaded bool) *entry { e := &entry{n: *inldep.Box(n)}; return e })
}

//noalloc:root
func (Exported) MethodLiteralBesideCallInCompute(n int) {
	m.Compute(n, func(old *entry, loaded bool) *entry { inldep.Keep(map[string]any{"n": n}); return old })
}

//noalloc:root
func (Exported) MethodDirectClean(n int) int { return inldep.Wrap(n).Get() }

//noalloc:root
func (Exported) MethodDirectEscapes(n int) { sinkR = inldep.Wrap(n) }

// unexported has the same roots as methods of an unexported type.
type unexported struct{}

//noalloc:root
func (*unexported) MethodReserve(n int) *inldep.Reservation { return inldep.Reserve(n) }

//noalloc:root
func (*unexported) MethodNew(n int) *inldep.Limiter { return inldep.NewLimiter(n) }

//noalloc:root
func (*unexported) MethodReserveInCompute(n int) {
	m.Compute(n, func(old *entry, loaded bool) *entry { sinkR = inldep.Reserve(n); return old })
}

//noalloc:root
func (*unexported) MethodEntryInCompute(n int) {
	m.Compute(n, func(old *entry, loaded bool) *entry { return &entry{l: inldep.NewLimiter(n)} })
}

//noalloc:root
func (*unexported) MethodEntry() *entry { return &entry{} }

//noalloc:root
func (*unexported) MethodEntryOfLocalInCompute(n int) {
	m.Compute(n, func(old *entry, loaded bool) *entry { e := &entry{n: inldep.Reserve(n).Get()}; return e })
}

//noalloc:root
func (*unexported) MethodLocalInCompute(n int) {
	m.Compute(n, func(old *entry, loaded bool) *entry { _ = inldep.Reserve(n).Get(); return old })
}

//noalloc:root
func (*unexported) MethodCleanCompute(n int) {
	m.Compute(n, func(old *entry, loaded bool) *entry { return old })
}

//noalloc:root
func (*unexported) MethodDyn(n int) {
	f := func() {}
	if n > 0 {
		f = func() { sinkR = nil }
	}
	f()
}

//noalloc:root
func (*unexported) MethodBoxInCompute(n int) {
	m.Compute(n, func(old *entry, loaded bool) *entry { sinkI = inldep.Box(n); return old })
}

//noalloc:root
func (*unexported) MethodBoxKeptInCompute(n int) {
	m.Compute(n, func(old *entry, loaded bool) *entry { old.n = *inldep.Box(n); return old })
}

//noalloc:root
func (*unexported) MethodEntryOfBoxInCompute(n int) {
	m.Compute(n, func(old *entry, loaded bool) *entry { e := &entry{n: *inldep.Box(n)}; return e })
}

//noalloc:root
func (*unexported) MethodLiteralBesideCallInCompute(n int) {
	m.Compute(n, func(old *entry, loaded bool) *entry { inldep.Keep(map[string]any{"n": n}); return old })
}

//noalloc:root
func (*unexported) MethodDirectClean(n int) int { return inldep.Wrap(n).Get() }

//noalloc:root
func (*unexported) MethodDirectEscapes(n int) { sinkR = inldep.Wrap(n) }

// FuncReserveAndBoxInCompute calls two allocators on one line of a closure
// inlined into a generic method.
//
//noalloc:root
func FuncReserveAndBoxInCompute(n int) {
	m.Compute(n, func(old *entry, loaded bool) *entry { sinkR = inldep.Reserve(n); sinkI = inldep.Box(n); return old })
}
