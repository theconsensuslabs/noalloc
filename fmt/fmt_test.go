package fmt

import (
	"errors"
	stdfmt "fmt"
	"math"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
	"unsafe"

	"github.com/theconsensuslabs/noalloc/alloctest"
)

// value is one argument as this package takes it and as fmt takes it.
type value struct {
	arg Arg
	std any
}

func strings_() []value {
	var out []value
	for _, s := range []string{"", "hi", "héllo", "tab\t\"q\"\\", "\xff\xfe ok", "日本語テキスト", strings.Repeat("long ", 9)} {
		out = append(out, value{S(s), s})
	}
	return out
}

func bytes_() []value {
	var out []value
	for _, b := range [][]byte{nil, {}, []byte("hi"), []byte("é\x00\xff")} {
		out = append(out, value{B(b), b})
	}
	return out
}

func ints() []value {
	return []value{
		{I(0), 0}, {I(1), 1}, {I(-1), -1}, {I(42), 42}, {I(-12345), -12345},
		{I(math.MaxInt64), math.MaxInt64}, {I(math.MinInt64), math.MinInt64},
		{I(int8(-5)), int8(-5)}, {I(int16(300)), int16(300)}, {I(int32(-70000)), int32(-70000)}, {I(int64(7)), int64(7)},
		{U(uint(0)), uint(0)}, {U(uint8(200)), uint8(200)}, {U(uint16(65535)), uint16(65535)},
		{U(uint32(1 << 31)), uint32(1 << 31)}, {U(uint64(math.MaxUint64)), uint64(math.MaxUint64)}, {U(uintptr(9)), uintptr(9)},
	}
}

func floats() []value {
	var out []value
	for _, f := range []float64{0, math.Copysign(0, -1), 1.5, -2.25, 1e21, 1e20, 1e-7, 123456.789, 0.1, 3, math.NaN(), math.Inf(1), math.Inf(-1)} {
		out = append(out, value{F(f), f})
	}
	return out
}

func bools() []value { return []value{{T(true), true}, {T(false), false}} }

func errs() []value {
	return []value{{E(errors.New("boom")), errors.New("boom")}, {E(errors.New("é \"x\"")), errors.New("é \"x\"")}, {E(nil), nil}}
}

func durations() []value {
	var out []value
	for _, d := range []time.Duration{0, 999, 1500, time.Microsecond + 7, 1500 * time.Millisecond, -3 * time.Hour, 26*time.Hour + 3*time.Second + 5, math.MinInt64} {
		out = append(out, value{D(d), d})
	}
	return out
}

// specs is every combination of flags, width, and precision with verb.
func specs(verbs string) []string {
	var out []string
	flagSets := []string{"", "-", "+", " ", "0", "-0", "+0", " 0", "+-", "+ "}
	widths := []string{"", "1", "5", "12"}
	precs := []string{"", ".", ".0", ".2", ".7"}
	for _, v := range verbs {
		for _, f := range flagSets {
			for _, w := range widths {
				for _, p := range precs {
					out = append(out, "%"+f+w+p+string(v))
				}
			}
		}
	}
	return out
}

// TestAppendfMatchesFmt compares Appendf with fmt.Appendf for every
// supported verb, flag, width, and precision on every kind of argument,
// including verbs that do not suit the argument.
func TestAppendfMatchesFmt(t *testing.T) {
	groups := []struct {
		name   string
		values []value
		verbs  string
	}{
		{"string", strings_(), "vsqxXdt"},
		{"bytes", bytes_(), "vsqxXdt"},
		{"int", ints(), "vdxXbosf"},
		{"float", floats(), "vfFeEgGdsq"},
		{"bool", bools(), "vtsd"},
		{"error", errs(), "vsqxX"},
		{"duration", durations(), "vsdxXqbo"},
	}
	n := 0
	for _, g := range groups {
		for _, spec := range specs(g.verbs) {
			for _, v := range g.values {
				format := "<" + spec + ">"
				want := stdfmt.Appendf(nil, format, v.std)
				got := Appendf(nil, format, v.arg)
				n++
				if string(got) != string(want) {
					t.Errorf("%s: Appendf(%q, %#v) = %q, want %q", g.name, format, v.std, got, want)
				}
			}
		}
	}
	t.Logf("%d cases", n)
}

// TestAppendfMatchesFmtOnErrorForms compares the forms fmt writes for a
// missing argument, an extra one, a lone percent, and %%.
func TestAppendfMatchesFmtOnErrorForms(t *testing.T) {
	for _, c := range []struct {
		format string
		args   []value
	}{
		{"%d %s", []value{{I(1), 1}}},
		{"%d", nil},
		{"%5.2f%", []value{{F(1), 1.0}}},
		{"100%% %d%%", []value{{I(5), 5}}},
		{"%-8%|", nil},
		{"x", []value{{I(1), 1}, {S("a"), "a"}, {E(nil), nil}, {T(true), true}, {F(2.5), 2.5}}},
		{"%s", []value{{S("a"), "a"}, {D(time.Second), time.Second}}},
		{"%é", []value{}},
		{"plain", nil},
		{"%v %v %v", []value{{E(errors.New("e")), errors.New("e")}, {B([]byte{1, 2}), []byte{1, 2}}, {U(uint8(3)), uint8(3)}}},
	} {
		var args []Arg
		var std []any
		for _, a := range c.args {
			args = append(args, a.arg)
			std = append(std, a.std)
		}
		want := stdfmt.Appendf(nil, c.format, std...)
		if got := Appendf(nil, c.format, args...); string(got) != string(want) {
			t.Errorf("Appendf(%q) = %q, want %q", c.format, got, want)
		}
	}
}

type nilErr struct{ msg string }

func (e *nilErr) Error() string { return e.msg }

type panicErr struct{}

func (panicErr) Error() string { panic("boom") }

// TestErrorArgsMatchFmt compares every verb an error formats with, with
// flags, over error
// values whose Error method returns, panics, or is called on a nil pointer.
func TestErrorArgsMatchFmt(t *testing.T) {
	long := errors.New(strings.Repeat("long é ", 200))
	for _, err := range []error{nil, errors.New("e"), (*nilErr)(nil), panicErr{}, long, &nilErr{"x"}} {
		for _, format := range []string{"%v", "%s", "%q", "%x", "%X", "%10v", "%-10s|", "%.2s", "%+v", "<%v>"} {
			want := stdfmt.Sprintf(format, err)
			if got := Appendf(nil, format, E(err)); string(got) != want {
				t.Errorf("Appendf(%q, %#v) = %q, want %q", format, err, got, want)
			}
		}
	}
}

// TestHighFloatPrecisionsMatchFmt checks precisions past 64 digits, which
// Appendf writes as fmt does.
func TestHighFloatPrecisionsMatchFmt(t *testing.T) {
	for _, format := range []string{"%.65f", "%.100e", "%.300g", "%.65t", "%120.70f"} {
		want := stdfmt.Sprintf(format, 1.0/3)
		if got := Appendf(nil, format, F(1.0/3)); string(got) != want {
			t.Errorf("Appendf(%q) = %q, want %q", format, got, want)
		}
	}
	b, cut := AppendfBounded(make([]byte, 0, 380), "%.65f", F(1))
	if !cut || len(b) != 0 {
		t.Errorf("AppendfBounded of %%.65f into 380 bytes = %q, cut %v; want it cut before the float", b, cut)
	}
}

// unsupportedIn reports whether format asks for something Appendf writes as
// %!verb(unsupported) for one of the fuzz test's arguments, a string, an
// int, and a float in that order: a '#' flag, a '*' width, an [n] index, a
// verb no argument kind supports, or one its argument's kind does not.
func unsupportedIn(format string) bool {
	arg := 0
	for i := 0; i < len(format); i++ {
		if format[i] != '%' {
			continue
		}
		i++
		for i < len(format) && strings.IndexByte("+- 0#", format[i]) >= 0 {
			if format[i] == '#' {
				return true
			}
			i++
		}
		for i < len(format) && strings.IndexByte("0123456789", format[i]) >= 0 {
			i++
		}
		if i < len(format) && format[i] == '.' {
			i++
			for i < len(format) && strings.IndexByte("0123456789", format[i]) >= 0 {
				i++
			}
		}
		if i >= len(format) {
			return false
		}
		c := format[i]
		if c == '%' {
			continue
		}
		if strings.IndexByte("#*[TpcUOw", c) >= 0 {
			return true
		}
		switch arg {
		case 1:
			if strings.IndexByte("q", c) >= 0 {
				return true
			}
		case 2:
			if strings.IndexByte("bxX", c) >= 0 {
				return true
			}
		}
		arg++
	}
	return false
}

// TestAppendAndAppendlnMatchFmt compares Append and Appendln with fmt's, whose
// spacing depends on which neighbors are strings.
func TestAppendAndAppendlnMatchFmt(t *testing.T) {
	all := [][]value{
		{{S("a"), "a"}, {S("b"), "b"}},
		{{I(1), 1}, {I(2), 2}},
		{{S("a"), "a"}, {I(1), 1}, {I(2), 2}, {S("b"), "b"}, {F(1.5), 1.5}},
		{{E(errors.New("x")), errors.New("x")}, {T(false), false}, {D(time.Minute), time.Minute}, {E(nil), nil}},
		{},
	}
	for _, vs := range all {
		var args []Arg
		var std []any
		for _, a := range vs {
			args = append(args, a.arg)
			std = append(std, a.std)
		}
		if got, want := Append(nil, args...), stdfmt.Append(nil, std...); string(got) != string(want) {
			t.Errorf("Append = %q, want %q", got, want)
		}
		if got, want := Appendln(nil, args...), stdfmt.Appendln(nil, std...); string(got) != string(want) {
			t.Errorf("Appendln = %q, want %q", got, want)
		}
	}
}

// TestTheBoundedFormsNeverGrowTheirDestination checks what
// //noalloc:bounded says of AppendfBounded, AppendBounded, and
// AppendlnBounded: at every capacity, each returns its destination's own
// memory, with its capacity unchanged.
func TestTheBoundedFormsNeverGrowTheirDestination(t *testing.T) {
	args := []Arg{S("日本語 and more"), I(-42), U(uint64(1) << 63), F(-1.5e300), E(errors.New("boom")), T(true), S("q\n"), B([]byte("bytes")), D(1500 * time.Millisecond)}
	forms := map[string]func([]byte) ([]byte, bool){
		"AppendfBounded":  func(b []byte) ([]byte, bool) { return AppendfBounded(b, "%s=%d %x %.70f %v %t %q %x %v", args...) },
		"AppendBounded":   func(b []byte) ([]byte, bool) { return AppendBounded(b, args...) },
		"AppendlnBounded": func(b []byte) ([]byte, bool) { return AppendlnBounded(b, args...) },
	}
	for name, form := range forms {
		whole, _ := form(make([]byte, 0, 1<<12))
		for room := range len(whole) + 3 {
			mem := make([]byte, 2, room+2)
			got, _ := form(mem)
			if cap(got) != cap(mem) || unsafe.SliceData(got) != unsafe.SliceData(mem) {
				t.Errorf("%s at capacity %d: returned capacity %d of other memory", name, cap(mem), cap(got))
			}
		}
	}
}

// TestBoundedCutsAtARune checks that the bounded forms write a prefix of
// what Appendf writes, never past dst's capacity or into the middle of a
// UTF-8 sequence, report whether they cut it, and cut no more than a rune
// short of the capacity, or floatRoom short before a float.
func TestBoundedCutsAtARune(t *testing.T) {
	for _, c := range []struct {
		format string
		args   []Arg
		slack  int
	}{
		{"%s=%d %q %v|%x", []Arg{S("日本語"), I(-42), S("é\"x\"\n"), E(errors.New("boom")), S("hi")}, utf8.UTFMax - 1},
		{"%s %8.3f %s", []Arg{S("ab"), F(3.14159), S("end")}, floatRoom + 8},
	} {
		whole := Appendf(nil, c.format, c.args...)
		for room := range len(whole) + 3 {
			dst := make([]byte, 2, room+2)
			copy(dst, "> ")
			got, cut := AppendfBounded(dst, c.format, c.args...)
			if cap(got) != room+2 {
				t.Errorf("%q room %d: wrote past the capacity", c.format, room)
			}
			body := string(got[2:])
			if !strings.HasPrefix(string(whole), body) || !utf8.ValidString(body) {
				t.Errorf("%q room %d: wrote %q, not a whole-rune prefix of %q", c.format, room, body, whole)
			}
			if cut != (body != string(whole)) {
				t.Errorf("%q room %d: wrote %q and reported cut %v", c.format, room, body, cut)
			}
			if len(body) < min(room, len(whole))-c.slack {
				t.Errorf("%q room %d: wrote %d bytes, cut more than %d short", c.format, room, len(body), c.slack)
			}
		}
	}
}

// TestAppendfAllocatesNothing checks every kind of argument and the bounded
// form, into memory that has room.
func TestAppendfAllocatesNothing(t *testing.T) {
	buf := make([]byte, 0, 4096)
	err := errors.New("boom")
	long := strings.Repeat("é\"", 200)
	s, n, f := "slug", 12345, 2.5
	alloctest.Zero(t, "Appendf", func() {
		buf = Appendf(buf[:0], "%s %q %x %5d %-8.3f %t %v %v %v %v %q|%d%%",
			S(s), S(long), B(buf[:0]), I(n), F(f), T(true), E(err), D(1500*time.Millisecond), U(uint8(7)), E(nil), E(err), I(-n))
	})
	alloctest.Zero(t, "Appendf of the caller's stack", func() {
		var mem [32]byte
		digits := strconv.AppendInt(mem[:0], int64(n), 10)
		buf = Appendf(buf[:0], "%s %s", B(digits), S(string(digits)))
	})
	alloctest.Zero(t, "Append", func() { buf = Append(buf[:0], S(s), I(n), F(f), E(err)) })
	alloctest.Zero(t, "Appendln", func() { buf = Appendln(buf[:0], S(s), I(n), F(f), E(err)) })
	small := make([]byte, 0, 16)
	alloctest.Zero(t, "AppendfBounded cut", func() { small, _ = AppendfBounded(small[:0], "%s %q %f", S(long), S(long), F(f)) })
	alloctest.Zero(t, "Appendf bad verbs", func() { buf = Appendf(buf[:0], "%d %t %s %d", S(s), I(n), D(5), F(f), I(1)) })
}

// FuzzAppendfMatchesFmt compares Appendf with fmt.Appendf on any format
// string over a string, an int, and a float, skipping a format that asks for
// what Appendf does not support.
func FuzzAppendfMatchesFmt(f *testing.F) {
	f.Add("%s %d %f", "x", int64(1), 1.5)
	f.Add("%-08.3q|%+x|%e", "héllo", int64(-7), 1e300)
	f.Add("%%%5", "", int64(0), 0.0)
	f.Fuzz(func(t *testing.T, format, s string, i int64, x float64) {
		if unsupportedIn(format) {
			return
		}
		got := Appendf(nil, format, S(s), I(i), F(x))
		if want := stdfmt.Appendf(nil, format, s, i, x); string(got) != string(want) {
			t.Errorf("Appendf(%q, %q, %d, %v) = %q, want %q", format, s, i, x, got, want)
		}
	})
}

type myInt int

type myUint8 uint8

// verbArgs pairs each kind of Arg with the value fmt is given for it.
func verbArgs() []struct {
	arg Arg
	std any
} {
	boom := errors.New("boom")
	return []struct {
		arg Arg
		std any
	}{
		{S("hé\"y"), "hé\"y"}, {S(""), ""},
		{B([]byte{0, 255, 'a'}), []byte{0, 255, 'a'}}, {B(nil), []byte(nil)},
		{I(-42), -42}, {I(myInt(5)), myInt(5)}, {I(int8(-3)), int8(-3)},
		{U(uint8(200)), uint8(200)}, {U(myUint8(7)), myUint8(7)}, {U(uint64(1) << 63), uint64(1) << 63},
		{F(-2.5), -2.5}, {T(true), true}, {D(1500 * time.Millisecond), 1500 * time.Millisecond},
		{E(boom), boom}, {E(nil), error(nil)}, {Arg{}, nil},
	}
}

// TestEveryVerbOnEveryKindMatchesFmt formats every Arg kind under every verb
// fmt can be given, ASCII or not, alone and with flags, and compares with
// fmt. It skips what the package comment lists as unsupported, and an error
// under a verb that does not suit it, which is named "error" here; a named
// integer type is expected by its underlying type's name.
func TestEveryVerbOnEveryKindMatchesFmt(t *testing.T) {
	var verbs []string
	for c := rune(0x21); c < 0x7f; c++ {
		if strings.ContainsRune("+- 0#.123456789*[%TpcUOw", c) {
			continue
		}
		verbs = append(verbs, string(c))
	}
	verbs = append(verbs, "é", "日", "\U0001F600", "\xff")
	extra := strings.Repeat("x", 1)
	// An integer of a named type is named by its underlying type.
	named := strings.NewReplacer("fmt.myInt=", "int=", "fmt.myUint8=", "uint8=")
	for _, v := range verbs {
		for _, flag := range []string{"", "-6", "+.2", "08"} {
			format := "%" + flag + v
			for _, a := range verbArgs() {
				if a.arg.k == kindError && a.arg.n != 0 && !strings.Contains("vsxXq", v) {
					continue
				}
				if unsupportedVerb(a.arg.k, v) {
					continue
				}
				want := named.Replace(stdfmt.Sprintf(format, a.std))
				if got := string(Appendf(nil, format, a.arg)); got != want {
					t.Errorf("Appendf(%q, %#v) = %q, want %q", format, a.std, got, want)
				}
				// The same argument left over, as fmt lists it.
				want = named.Replace(stdfmt.Sprintf(extra, a.std))
				if a.arg.k == kindError && a.arg.n != 0 {
					continue
				}
				if got := string(Appendf(nil, extra, a.arg)); got != want {
					t.Errorf("Appendf(%q, %#v) = %q, want %q", extra, a.std, got, want)
				}
			}
		}
	}
}

// unsupportedVerb reports whether the package comment lists v as unsupported
// for an argument of kind k.
func unsupportedVerb(k kind, v string) bool {
	switch k {
	case kindInt, kindUint:
		return v == "q"
	case kindFloat:
		return v == "b" || v == "x" || v == "X"
	}
	return false
}
