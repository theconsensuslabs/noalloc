package noalloc

import (
	"crypto/sha256"
	"fmt"
	"hash/maphash"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/theconsensuslabs/noalloc/alloctest"
)

// sinkInt and sinkSum are what the exercisers write to, so the compiler keeps
// the calls.
var (
	sinkInt int
	sinkSum [sha256.Size]byte
)

// allowExercisers runs each allowlist entry that a test can vouch for the way
// the code it covers calls it, with its arguments made beforehand, so a run
// allocates only if the entry does.
func allowExercisers() map[string]func() {
	var mu sync.Mutex
	var rw sync.RWMutex
	var wg sync.WaitGroup
	text := "the quick brown fox jumps"
	seed := maphash.MakeSeed()
	n := 7
	// Empty, the longest that pads into one block, one that pads into two,
	// exactly one block, one byte past it, and several blocks.
	var msg [1000]byte
	lengths := []int{0, 55, 56, 64, 65, len(msg)}
	return map[string]func(){
		"(*sync.Mutex).*": func() { mu.Lock(); sinkInt = n; mu.Unlock() },
		"(*sync.RWMutex).*": func() {
			rw.RLock()
			sinkInt = n
			rw.RUnlock()
			rw.Lock()
			sinkInt = n
			rw.Unlock()
		},
		"(*sync.WaitGroup).*":     func() { wg.Add(1); wg.Done(); wg.Wait() },
		"hash/maphash.Comparable": func() { sinkInt = int(maphash.Comparable(seed, text)) },
		"crypto/sha256.Sum256": func() {
			for _, l := range lengths {
				sinkSum = sha256.Sum256(msg[:l])
			}
		},
	}
}

// TestAllowlistedFunctionsAllocateNothing parses the allowlist, and calls
// every entry whose kind a test vouches for, measured or amortized, counting
// its allocations: a release that makes one allocate, or an entry of those
// kinds with nothing here that calls it, fails.
func TestAllowlistedFunctionsAllocateNothing(t *testing.T) {
	a, err := parseAllow(strings.Split(Allowlist, "\n"))
	if err != nil {
		t.Fatal(err)
	}
	cases := allowExercisers()
	for name, kind := range a.assumed {
		if kind != "measured" && kind != "amortized" {
			continue
		}
		run, ok := cases[name]
		if !ok {
			t.Errorf("%s is allowlisted as %s with nothing that calls it; add a case to allowExercisers", name, kind)
			continue
		}
		alloctest.Zero(t, name+", which is allowlisted,", run)
	}
	for name := range cases {
		if _, ok := a.assumed[name]; !ok {
			t.Errorf("allowExercisers has a case for %s, which allow.txt does not list", name)
		}
	}
}

// TestAnUnlabeledAllowlistLineIsAnError checks that an allowlist line must
// say why its function allocates nothing, since what a function allocates is
// otherwise worked out from its code.
func TestAnUnlabeledAllowlistLineIsAnError(t *testing.T) {
	for _, l := range []string{"strings.Index", "append: strconv.AppendInt", "cache: (*sync.Map).Load", "amortized:"} {
		if _, err := parseAllow([]string{l}); err == nil {
			t.Errorf("%q parses", l)
		}
	}
	if _, err := parseAllow([]string{"amortized: (*sync.Mutex).* # the sudog cache", "debug: runtime.print*"}); err != nil {
		t.Error(err)
	}
}

// boundedModule is this repository's bounded package, which a caller checks
// from source by listing it in SourceModules.
const boundedModule = "github.com/theconsensuslabs/noalloc/bounded"

// TestEscaperModulesAllocateNothing checks noalloc's html/template, net/url,
// and fmt from source, with each call out of them judged by what the
// called code allocates: each append function they mark allocates only to
// grow its destination, and none holds an exemption.
func TestEscaperModulesAllocateNothing(t *testing.T) {
	for _, mod := range []struct {
		dir, path string
		allow     []string
	}{
		{"html/template", "github.com/theconsensuslabs/noalloc/html/template", nil},
		{"net/url", "github.com/theconsensuslabs/noalloc/net/url", nil},
		{"fmt", "github.com/theconsensuslabs/noalloc/fmt", nil},
	} {
		dir, err := filepath.Abs(mod.dir)
		if err != nil {
			t.Fatal(err)
		}
		res, err := Check(Config{Dir: dir, Patterns: []string{"."}, Module: mod.path, Root: dir, Allow: mod.allow,
			SummaryCache: summaryCacheDir})
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Roots) == 0 {
			t.Errorf("%s: no root was checked", mod.dir)
		}
		for _, f := range res.Findings {
			t.Errorf("%s allocates: %s", mod.dir, f)
		}
		for _, e := range res.Exemptions {
			t.Errorf("%s holds an exemption: %s", mod.dir, e.Key())
		}
	}
}

// TestBoundedAllocatesNothing checks bounded from source, every root it
// marks: none allocates outside the setup and responses it exempts.
func TestBoundedAllocatesNothing(t *testing.T) {
	dir, err := filepath.Abs("bounded")
	if err != nil {
		t.Fatal(err)
	}
	res, err := Check(Config{Dir: dir, Patterns: []string{"."}, Module: boundedModule, Root: dir,
		Allow: strings.Split(Allowlist, "\n")})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Roots) == 0 {
		t.Fatal("no root of bounded was checked")
	}
	for _, f := range res.Findings {
		t.Errorf("bounded allocates: %s", f)
	}
}

// TestAFreeListPutIsCheckedAgainstItsCallersFits checks a root that gives a
// value back to a FreeList: Put calls the value's Fits, so a Fits that
// allocates is reported, where it is defined, and one that does not passes.
func TestAFreeListPutIsCheckedAgainstItsCallersFits(t *testing.T) {
	dir, err := filepath.Abs("bounded")
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "putcaller.go")
	const caller = `package bounded

type kept struct{ b []byte }

var keptSink []byte

func (k *kept) Fits() bool { %s; return cap(k.b) <= 64 }

var keptList = NewFreeList[*kept](2)

//noalloc:root
func giveBack(k *kept) { keptList.Put(k) }
`
	for _, c := range []struct {
		fits  string
		found bool
	}{{"_ = keptSink", false}, {"keptSink = make([]byte, cap(k.b))", true}} {
		res, err := Check(Config{Dir: dir, Patterns: []string{"."}, Module: boundedModule, Root: dir,
			Allow: strings.Split(Allowlist, "\n"), Overlay: map[string][]byte{file: fmt.Appendf(nil, caller, c.fits)}})
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, f := range res.Findings {
			if strings.Contains(f.String(), "kept).Fits") {
				found = true
			}
		}
		if found != c.found {
			t.Errorf("with Fits doing %q, Fits was reported: %v, want %v; findings %v", c.fits, found, c.found, res.Findings)
		}
	}
}

// TestAFreeListMissIsCheckedAtItsCaller checks a root that takes a value from
// a FreeList and makes its own on a miss: the caller's constructor is
// reported where it is defined when it allocates, and passes when it does not.
func TestAFreeListMissIsCheckedAtItsCaller(t *testing.T) {
	dir, err := filepath.Abs("bounded")
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "getcaller.go")
	const caller = `package bounded

type taken struct{ b []byte }

func (*taken) Fits() bool { return true }

var spareTaken taken

func newTaken() *taken { %s }

var takenList = NewFreeList[*taken](2)

//noalloc:root
func take() *taken {
	if v, ok := takenList.Get(); ok {
		return v
	}
	return newTaken()
}
`
	for _, c := range []struct {
		body  string
		found bool
	}{{"return &spareTaken", false}, {"return &taken{b: make([]byte, 0, 64)}", true}} {
		res, err := Check(Config{Dir: dir, Patterns: []string{"."}, Module: boundedModule, Root: dir,
			Allow: strings.Split(Allowlist, "\n"), Overlay: map[string][]byte{file: fmt.Appendf(nil, caller, c.body)}})
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, f := range res.Findings {
			if strings.Contains(f.String(), "newTaken") {
				found = true
			}
		}
		if found != c.found {
			t.Errorf("with the constructor doing %q, it was reported: %v, want %v; findings %v", c.body, found, c.found, res.Findings)
		}
	}
}
