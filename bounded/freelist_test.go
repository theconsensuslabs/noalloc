package bounded

import (
	"runtime"
	"sync"
	"testing"

	"github.com/theconsensuslabs/noalloc/alloctest"
)

// block, number, and counter always fit; a smallBuf fits while its capacity
// is 64 bytes or less.
type (
	block    [64]byte
	number   int
	counter  int
	smallBuf []byte
)

func (*block) Fits() bool     { return true }
func (number) Fits() bool     { return true }
func (*counter) Fits() bool   { return true }
func (b smallBuf) Fits() bool { return cap(b) <= 64 }

// Values a FreeList keeps survive a garbage collection, so getting them back
// after one makes nothing, where a sync.Pool would have emptied itself.
func TestAFreeListKeepsItsValuesAcrossACollection(t *testing.T) {
	made := 0
	l := NewFreeList[*block](4)
	get := func() *block {
		if v, ok := l.Get(); ok {
			return v
		}
		made++
		return new(block)
	}
	var held [4]*block
	for i := range held {
		held[i] = get()
	}
	for _, v := range held {
		l.Put(v)
	}
	runtime.GC()
	runtime.GC()
	c := alloctest.Measure(t, func() {
		for i := range held {
			held[i] = get()
		}
		for _, v := range held {
			l.Put(v)
		}
	})
	if c.Bytes != 0 || made != 4 {
		t.Fatalf("getting 4 kept values after a collection made %d values in all and allocated %s", made, c)
	}
}

// A FreeList holds at most what it was made to keep: a Put past that drops
// the value, and a Get past what it holds reports a miss.
func TestAFreeListKeepsNoMoreThanItsLimit(t *testing.T) {
	l := NewFreeList[number](2)
	for v := range 5 {
		l.Put(number(v))
	}
	if l.Kept() != 2 {
		t.Fatalf("after 5 puts the list keeps %d, want 2", l.Kept())
	}
	var got [3]number
	var ok [3]bool
	for i := range got {
		got[i], ok[i] = l.Get()
	}
	if got != [3]number{0, 1, 0} || ok != [3]bool{true, true, false} {
		t.Fatalf("three gets from a list keeping 0 and 1 returned %v, %v, want [0 1 0], [true true false]", got, ok)
	}
}

// A value grown past what its Fits allows is dropped rather than kept, so one
// large use leaves nothing large behind.
func TestAFreeListDropsAValueGrownPastItsBound(t *testing.T) {
	l := NewFreeList[smallBuf](4)
	l.Put(append(make(smallBuf, 0, 64), make([]byte, 1<<20)...))
	if l.Kept() != 0 {
		t.Fatalf("a value grown to 1 MB past a 64-byte bound was kept")
	}
	l.Put(make(smallBuf, 0, 64))
	if l.Kept() != 1 {
		t.Fatalf("a value within its bound was not kept")
	}
}

// Goroutines sharing a FreeList never get the same value at once.
func TestAFreeListHandsAValueToOneGoroutineAtATime(t *testing.T) {
	l := NewFreeList[*counter](4)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 1000 {
				v, ok := l.Get()
				if !ok {
					v = new(counter)
				}
				*v++
				if *v != 1 {
					t.Error("a value was handed to two goroutines at once")
				}
				*v--
				l.Put(v)
			}
		})
	}
	wg.Wait()
}
