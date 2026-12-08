package bounded

// A FreeList keeps up to a fixed number of values for reuse: values that are
// worth keeping whole between uses, such as an encoder or a parser with the
// memory it has grown, which a Pool's zeroed chunks cannot hold. Unlike a
// sync.Pool, a garbage collection never empties it, so a caller makes a new
// value only while more are in use at once than it keeps. One given back past that is
// dropped, as is one whose Fits reports it has grown past what one kept value
// may hold, so what the list holds stays bounded however large one use grew a
// value. Any number of goroutines may share one.
type FreeList[T Keepable] struct {
	free chan T
}

// Keepable is a value a FreeList can keep. Fits reports whether the value is
// within the memory one kept value may hold.
type Keepable interface {
	Fits() bool
}

// NewFreeList makes a FreeList that keeps up to keep values.
func NewFreeList[T Keepable](keep int) *FreeList[T] {
	if keep < 1 {
		panic("bounded: a free list needs to keep at least one value")
	}
	return &FreeList[T]{free: make(chan T, keep)}
}

// Get is a kept value and true, or false when none is kept, in which case the
// caller makes a value of its own.
//
//noalloc:root
func (l *FreeList[T]) Get() (T, bool) {
	select {
	case v := <-l.free:
		return v, true
	default:
		var zero T
		return zero, false
	}
}

// Put keeps v for a later Get, or drops it when it does not fit or the list
// already keeps as many as it can. It is checked where it is called, against
// that caller's Fits.
func (l *FreeList[T]) Put(v T) {
	if !v.Fits() {
		return
	}
	select {
	case l.free <- v:
	default:
	}
}

// Kept is how many values the list holds now.
//
//noalloc:root
func (l *FreeList[T]) Kept() int { return len(l.free) }
