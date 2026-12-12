// Package inldep is a dependency whose function boxes the result of a call
// the compiler inlines into it.
package inldep

func twice(n int) int { return n * 2 }

// Boxed boxes what twice returns.
//
//go:noinline
func Boxed(n int) any { return twice(n) }

// Unboxed returns what twice returns.
//
//go:noinline
func Unboxed(n int) int { return twice(n) }

var hook func(int) int

// Install keeps a closure over n, which allocates the closure.
//
//go:noinline
func Install(n int) { hook = func(m int) int { return m + n } }

// Hook runs the closure Install kept, which allocates nothing.
//
//go:noinline
func Hook(m int) int { return hook(m) }

// Values returns a closure over xs, which a caller that inlines it can keep
// on its stack.
func Values(xs []int) func(func(int) bool) {
	return func(yield func(int) bool) {
		for _, x := range xs {
			if !yield(x) {
				return
			}
		}
	}
}

// Total ranges over Values, inlined.
//
//go:noinline
func Total(xs []int) int {
	t := 0
	for x := range Values(xs) {
		t += x
	}
	return t
}

type counter struct{ n int }

// newCounter returns a counter, which escapes unless the call is inlined.
func newCounter() *counter { return new(counter) }

// Count keeps the counter newCounter, inlined, makes on its stack.
//
//go:noinline
func Count(b []byte) int {
	c := newCounter()
	c.n = len(b)
	return c.n
}

// A Reservation is what Reserve returns.
type Reservation struct{ n int }

// Reserve returns a pointer to a local, which the compiler moves to the heap
// in each caller it inlines Reserve into.
func Reserve(n int) *Reservation {
	r := Reservation{n: n}
	return &r
}

// A Limiter is what NewLimiter makes.
type Limiter struct{ n int }

// NewLimiter returns a composite literal's address, which escapes in each
// caller it is inlined into.
func NewLimiter(n int) *Limiter { return &Limiter{n: n} }

// A Map holds one value, which Compute replaces with what f returns.
type Map[K comparable, V any] struct {
	k K
	v V
}

// Compute calls f with the value and keeps what it returns. The compiler
// inlines it, and f with it.
func (m *Map[K, V]) Compute(k K, f func(old V, loaded bool) V) {
	m.k, m.v = k, f(m.v, m.k == k)
}

// Get returns what r holds.
func (r *Reservation) Get() int { return r.n }

var sinkM map[string]any

// Keep keeps m and a map of its own. The compiler never inlines it.
//
//go:noinline
func Keep(m map[string]any) {
	sinkM = map[string]any{"m": m}
}

// Box returns a pointer to a copy of v. A generic function is compiled only
// where it is instantiated, so its package's own compile reports nothing of it.
func Box[T any](v T) *T { return &v }

func newRes(n int) *Reservation { return &Reservation{n: n} }

// Wrap returns what newRes, inlined, returns. The literal escapes in Wrap's
// own compile, and stays local in a caller that inlines Wrap and keeps it.
func Wrap(n int) *Reservation { return newRes(n) }
