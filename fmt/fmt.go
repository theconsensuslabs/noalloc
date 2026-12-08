// Adapted from Go: Appendf's verb handling from fmt (format.go and print.go),
// quote and escapeRune from strconv (quote.go), and formatDuration, fmtFrac,
// and fmtInt from time (time.go):
//
// Copyright 2009 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the GO_LICENSE file.
//
// Arg's typed constructors, rather than an interface{} per argument, follow
// zap's zapcore.Field and log/slog's Value.

// Package fmt formats printf-style without allocating. Each argument is an
// Arg built by a typed constructor, S for a string, I for an int, E for an
// error, so nothing is boxed into an interface, and Appendf appends what
// fmt.Appendf appends for the same values.
//
// Supported: the verbs %v %s %q %x %X for strings and byte slices, %v %d %x
// %X %b %o for integers, %v %f %F %e %E %g %G for floats, %v %t for bools,
// %v %s %q %x %X for errors, and %v %s %d for durations; a width and a
// precision; the flags '-', '+', ' ', and '0'; and %%. A missing argument,
// an extra one, and a verb that does not suit its argument are written in
// fmt's %!verb(type=value) forms, with these differences: an integer of a
// named type is named by its underlying type, an error by "error" with its
// text. Anything else (the '#' flag, a '*' width, an [n]
// index, %T, %p, %c, %U, %q for an integer, and %b %x %X for a float) writes
// %!verb(unsupported).
//
// Formatting calls no method of an argument, so an Arg's memory does not
// escape: a string or byte slice can be built on the caller's stack.
package fmt

import (
	stdfmt "fmt"
	"math"
	"reflect"
	"strconv"
	"time"
	"unicode/utf8"
	"unsafe"
)

type kind uint8

const (
	kindString kind = iota + 1
	kindBytes
	kindInt
	kindUint
	kindFloat
	kindBool
	kindError
	kindDuration
)

// An Arg is one value to format, held as its own type rather than boxed.
type Arg struct {
	s    string
	n    uint64
	k    kind
	name string
}

// S is a string argument.
func S(s string) Arg { return Arg{s: s, k: kindString, name: "string"} }

// B is a byte slice argument, which must not change until it is formatted.
func B(b []byte) Arg {
	return Arg{s: unsafe.String(unsafe.SliceData(b), len(b)), k: kindBytes, name: "[]uint8"}
}

// Signed and Unsigned are the integer types I and U take.
type (
	Signed interface {
		~int | ~int8 | ~int16 | ~int32 | ~int64
	}
	Unsigned interface {
		~uint | ~uint8 | ~uint16 | ~uint32 | ~uint64 | ~uintptr
	}
)

// I is a signed integer argument.
func I[T Signed](v T) Arg {
	return Arg{n: uint64(int64(v)), k: kindInt, name: kindName(reflect.TypeFor[T]().Kind())}
}

// kindName is the name of an integer kind.
func kindName(k reflect.Kind) string {
	switch k {
	case reflect.Int:
		return "int"
	case reflect.Int8:
		return "int8"
	case reflect.Int16:
		return "int16"
	case reflect.Int32:
		return "int32"
	case reflect.Int64:
		return "int64"
	case reflect.Uint:
		return "uint"
	case reflect.Uint8:
		return "uint8"
	case reflect.Uint16:
		return "uint16"
	case reflect.Uint32:
		return "uint32"
	case reflect.Uint64:
		return "uint64"
	}
	return "uintptr"
}

// U is an unsigned integer argument.
func U[T Unsigned](v T) Arg {
	return Arg{n: uint64(v), k: kindUint, name: kindName(reflect.TypeFor[T]().Kind())}
}

// F is a float argument.
func F(v float64) Arg { return Arg{n: math.Float64bits(v), k: kindFloat, name: "float64"} }

// T is a bool argument.
func T(v bool) Arg {
	var n uint64
	if v {
		n = 1
	}
	return Arg{n: n, k: kindBool, name: "bool"}
}

// E is an error argument, its text read from Error here, so formatting it
// calls no method. A nil error formats as fmt formats a nil interface, and
// one whose Error method panics as fmt formats it: "<nil>" for a nil
// pointer, and otherwise %!verb(PANIC=Error method: the panic's value).
func E(err error) (a Arg) {
	if err == nil {
		return Arg{k: kindError, name: "error"}
	}
	defer func() {
		if r := recover(); r != nil {
			a = errorPanic(err, r)
		}
	}()
	return Arg{s: err.Error(), n: errorText, k: kindError, name: "error"}
}

// The values of an error Arg's n.
const (
	errorNil = iota
	errorText
	errorNilPointer
	errorPanicked
)

// errorPanic is the Arg for err, whose Error method panicked with r.
func errorPanic(err error, r any) Arg {
	if v := reflect.ValueOf(err); v.Kind() == reflect.Pointer && v.IsNil() {
		return Arg{n: errorNilPointer, k: kindError, name: "error"}
	}
	return Arg{s: stdfmt.Sprint(r), n: errorPanicked, k: kindError, name: "error"}
}

// D is a duration argument, formatted as Duration.String writes it for %v
// and %s, and as an integer for %d.
func D(d time.Duration) Arg { return Arg{n: uint64(d), k: kindDuration, name: "time.Duration"} }

// Appendf appends what fmt.Appendf(dst, format, args...) appends for the
// values args hold, with the differences the package comment lists.
//
//noalloc:append
func Appendf(dst []byte, format string, args ...Arg) []byte {
	var p printer
	return p.doPrintf(dst, format, args)
}

// Append appends what fmt.Append appends: the values, with a space between
// two that are not strings.
//
//noalloc:append
func Append(dst []byte, args ...Arg) []byte {
	var p printer
	return p.doPrint(dst, args)
}

// Appendln appends what fmt.Appendln appends: the values with a space
// between each two, then a newline.
//
//noalloc:append
func Appendln(dst []byte, args ...Arg) []byte {
	var p printer
	return p.doPrintln(dst, args)
}

// AppendfBounded is Appendf into dst's capacity: what does not fit is cut, at
// the start of a UTF-8 sequence, and cut reports whether anything was. A
// float that may not fit ends the text there, up to 380 bytes, plus its
// precision past 64, short of the capacity.
//
//noalloc:bounded
func AppendfBounded(dst []byte, format string, args ...Arg) (b []byte, cut bool) {
	return bounded(dst, doPrintf, format, args)
}

// AppendBounded is Append as AppendfBounded is Appendf.
//
//noalloc:bounded
func AppendBounded(dst []byte, args ...Arg) (b []byte, cut bool) {
	return bounded(dst, doPrint, "", args)
}

// AppendlnBounded is Appendln as AppendfBounded is Appendf.
//
//noalloc:bounded
func AppendlnBounded(dst []byte, args ...Arg) (b []byte, cut bool) {
	return bounded(dst, doPrintln, "", args)
}

// The ways of printing.
const (
	doPrintf = iota
	doPrint
	doPrintln
)

// bounded prints the way how says into dst's capacity.
//
//noalloc:append
func bounded(dst []byte, how int, format string, args []Arg) ([]byte, bool) {
	p := printer{bound: true}
	b := p.do(dst, how, format, args)
	return b, p.cut
}

// do prints the way how says.
//
//noalloc:append
func (p *printer) do(b []byte, how int, format string, args []Arg) []byte {
	switch how {
	case doPrintf:
		return p.doPrintf(b, format, args)
	case doPrint:
		return p.doPrint(b, args)
	}
	return p.doPrintln(b, args)
}

// Each of printer's methods that writes takes what is written so far and
// returns it with what it wrote, as append does, rather than keeping it in
// the printer, which would let it escape.

// str writes s: all of it, or, when the printer is bound, what fits in b's
// capacity.
//
//noalloc:append
func (p *printer) str(b []byte, s string) []byte {
	if p.cut {
		return b
	}
	if p.bound && len(s) > cap(b)-len(b) {
		k := cap(b) - len(b)
		for k > 0 && k < len(s) && !utf8.RuneStart(s[k]) {
			k--
		}
		p.cut = true
		return append(b, s[:k]...)
	}
	return append(b, s...)
}

//noalloc:append
func (p *printer) bytes(b, s []byte) []byte {
	return p.str(b, unsafe.String(unsafe.SliceData(s), len(s)))
}

//noalloc:append
func (p *printer) byte(b []byte, c byte) []byte {
	if p.cut {
		return b
	}
	if p.bound && len(b) == cap(b) {
		p.cut = true
		return b
	}
	return append(b, c)
}

// repeat writes n copies of c.
//
//noalloc:append
func (p *printer) repeat(b []byte, c byte, n int) []byte {
	const run = "                                "
	const zeros = "00000000000000000000000000000000"
	chunk := run
	if c == '0' {
		chunk = zeros
	}
	for n > 0 {
		k := min(n, len(chunk))
		b = p.str(b, chunk[:k])
		n -= k
	}
	return b
}

// flags are a verb's flags, width, and precision, as fmt's fmtFlags.
type flags struct {
	wid, prec               int
	widPresent, precPresent bool
	minus, plus, space      bool
	zero, sharp             bool
	sharpV                  bool
}

type printer struct {
	f flags
	// bound is whether what is written stays within the capacity it was
	// given, and cut whether some did not fit.
	bound, cut bool
	// scratch holds a number's digits, sign, and prefix.
	scratch [72]byte
	// wide is the verb being formatted when it is not ASCII, which the
	// formatters are given as utf8.RuneSelf.
	wide rune
}

// verbRune is the verb a formatter was given, as written.
func (p *printer) verbRune(verb byte) rune {
	if verb >= utf8.RuneSelf {
		return p.wide
	}
	return rune(verb)
}

// padding writes n bytes of padding, zeros when the zero flag is set.
//
//noalloc:append
func (p *printer) padding(b []byte, n int) []byte {
	if n <= 0 {
		return b
	}
	c := byte(' ')
	if p.f.zero && !p.f.minus {
		c = '0'
	}
	b = p.repeat(b, c, n)
	return b
}

// padString writes s padded to the width, counted in runes.
//
//noalloc:append
func (p *printer) padString(b []byte, s string) []byte {
	if !p.f.widPresent || p.f.wid == 0 {
		b = p.str(b, s)
		return b
	}
	width := p.f.wid - utf8.RuneCountInString(s)
	if !p.f.minus {
		b = p.padding(b, width)
		b = p.str(b, s)
	} else {
		b = p.str(b, s)
		b = p.padding(b, width)
	}
	return b
}

// truncate cuts s to the precision, counted in runes.
func (p *printer) truncate(s string) string {
	if p.f.precPresent {
		n := p.f.prec
		for i := range s {
			n--
			if n < 0 {
				return s[:i]
			}
		}
	}
	return s
}

//noalloc:append
func (p *printer) fmtString(b []byte, s string, verb byte, a *Arg) []byte {
	switch verb {
	case 'v', 's':
		if p.f.sharpV {
			b = p.unsupported(b, verb)
			return b
		}
		b = p.padString(b, p.truncate(s))
	case 'q':
		b = p.fmtQ(b, p.truncate(s))
	case 'x':
		b = p.fmtHex(b, s, "0123456789abcdef")
	case 'X':
		b = p.fmtHex(b, s, "0123456789ABCDEF")
	default:
		b = p.badVerb(b, verb, a)
	}
	return b
}

// fmtQ writes s quoted, as strconv.Quote, or QuoteToASCII with the plus
// flag, quotes it, padded to the width.
//
//noalloc:append
func (p *printer) fmtQ(b []byte, s string) []byte {
	width := 0
	if p.f.widPresent {
		width = p.f.wid - 2 - quotedRunes(s, p.f.plus)
	}
	if !p.f.minus {
		b = p.padding(b, width)
	}
	b = p.byte(b, '"')
	b = p.quote(b, s)
	b = p.byte(b, '"')
	if p.f.minus {
		b = p.padding(b, width)
	}
	return b
}

// quote writes s quoted without its quotes, as strconv's appendQuotedWith
// writes it, with only ASCII when the plus flag is set.
//
//noalloc:append
func (p *printer) quote(b []byte, s string) []byte {
	for width := 0; len(s) > 0; s = s[width:] {
		var esc [10]byte
		var n int
		esc, n, width = escapeNext(s, p.f.plus)
		if n == 0 {
			b = p.str(b, s[:width])
		} else {
			b = p.bytes(b, esc[:n])
		}
	}
	return b
}

// quotedRunes is how many runes quote writes for s.
func quotedRunes(s string, ascii bool) int {
	runes := 0
	for width := 0; len(s) > 0; s = s[width:] {
		var n int
		_, n, width = escapeNext(s, ascii)
		runes += max(n, 1)
	}
	return runes
}

// escapeNext is the escape for the rune s starts with, n bytes long or none
// when it is written as itself, and the rune's width in s.
func escapeNext(s string, ascii bool) (esc [10]byte, n, width int) {
	r := rune(s[0])
	width = 1
	if r >= utf8.RuneSelf {
		r, width = utf8.DecodeRuneInString(s)
	}
	if width == 1 && r == utf8.RuneError {
		esc[0], esc[1], esc[2], esc[3] = '\\', 'x', lowerhex[s[0]>>4], lowerhex[s[0]&0xF]
		return esc, 4, 1
	}
	esc, n = escapeRune(r, ascii)
	return esc, n, width
}

const lowerhex = "0123456789abcdef"

// escapeRune is strconv's appendEscapedRune for a double quote: the escape
// Quote, or QuoteToASCII when ascii is set, writes for r, n bytes long, or no
// bytes when r is written as itself.
func escapeRune(r rune, ascii bool) (esc [10]byte, n int) {
	if r == '"' || r == '\\' {
		esc[0], esc[1] = '\\', byte(r)
		return esc, 2
	}
	if ascii {
		if r < utf8.RuneSelf && strconv.IsPrint(r) {
			return esc, 0
		}
	} else if strconv.IsPrint(r) {
		return esc, 0
	}
	esc[0] = '\\'
	switch r {
	case '\a':
		esc[1] = 'a'
		return esc, 2
	case '\b':
		esc[1] = 'b'
		return esc, 2
	case '\f':
		esc[1] = 'f'
		return esc, 2
	case '\n':
		esc[1] = 'n'
		return esc, 2
	case '\r':
		esc[1] = 'r'
		return esc, 2
	case '\t':
		esc[1] = 't'
		return esc, 2
	case '\v':
		esc[1] = 'v'
		return esc, 2
	}
	switch {
	case r < ' ' || r == 0x7f:
		esc[1], esc[2], esc[3] = 'x', lowerhex[byte(r)>>4], lowerhex[byte(r)&0xF]
		return esc, 4
	case !utf8.ValidRune(r):
		r = 0xFFFD
		fallthrough
	case r < 0x10000:
		esc[1] = 'u'
		n = 2
		for s := 12; s >= 0; s -= 4 {
			esc[n] = lowerhex[r>>uint(s)&0xF]
			n++
		}
		return esc, n
	default:
		esc[1] = 'U'
		n = 2
		for s := 28; s >= 0; s -= 4 {
			esc[n] = lowerhex[r>>uint(s)&0xF]
			n++
		}
		return esc, n
	}
}

// fmtHex is fmt's fmtSbx for a string, without the sharp flag.
//
//noalloc:append
func (p *printer) fmtHex(b []byte, s, digits string) []byte {
	length := len(s)
	if p.f.precPresent && p.f.prec < length {
		length = p.f.prec
	}
	width := 2 * length
	if width > 0 && p.f.space {
		width += length - 1
	}
	if width == 0 {
		if p.f.widPresent {
			b = p.padding(b, p.f.wid)
		}
		return b
	}
	if p.f.widPresent && p.f.wid > width && !p.f.minus {
		b = p.padding(b, p.f.wid-width)
	}
	for i := range length {
		if p.f.space && i > 0 {
			b = p.byte(b, ' ')
		}
		c := s[i]
		b = p.byte(b, digits[c>>4])
		b = p.byte(b, digits[c&0xF])
	}
	if p.f.widPresent && p.f.wid > width && p.f.minus {
		b = p.padding(b, p.f.wid-width)
	}
	return b
}

// fmtInteger is fmt's fmtInteger without the sharp flag and %O.
//
//noalloc:append
func (p *printer) fmtInteger(b []byte, u uint64, base int, signed bool, digits string) []byte {
	negative := signed && int64(u) < 0
	if negative {
		u = -u
	}
	prec := 0
	if p.f.precPresent {
		prec = p.f.prec
		if prec == 0 && u == 0 {
			old := p.f.zero
			p.f.zero = false
			b = p.padding(b, p.f.wid)
			p.f.zero = old
			return b
		}
	} else if p.f.zero && !p.f.minus && p.f.widPresent {
		prec = p.f.wid
		if negative || p.f.plus || p.f.space {
			prec--
		}
	}
	buf := p.scratch[:]
	i := len(buf)
	for u >= uint64(base) {
		i--
		buf[i] = digits[u%uint64(base)]
		u /= uint64(base)
	}
	i--
	buf[i] = digits[u]
	nd := len(buf) - i
	var sign byte
	switch {
	case negative:
		sign = '-'
	case p.f.plus:
		sign = '+'
	case p.f.space:
		sign = ' '
	}
	total := max(nd, prec)
	if sign != 0 {
		total++
	}
	left, right := 0, 0
	if p.f.widPresent && p.f.wid > total {
		if p.f.minus {
			right = p.f.wid - total
		} else {
			left = p.f.wid - total
		}
	}
	b = p.repeat(b, ' ', left)
	if sign != 0 {
		b = p.byte(b, sign)
	}
	b = p.repeat(b, '0', prec-nd)
	b = p.bytes(b, buf[i:])
	b = p.repeat(b, ' ', right)
	return b
}

//noalloc:append
func (p *printer) fmtInt(b []byte, a *Arg, verb byte) []byte {
	signed := a.k == kindInt || a.k == kindDuration
	switch verb {
	case 'v', 'd':
		if p.f.sharpV {
			b = p.unsupported(b, verb)
			return b
		}
		b = p.fmtInteger(b, a.n, 10, signed, "0123456789abcdefx")
	case 'x':
		b = p.fmtInteger(b, a.n, 16, signed, "0123456789abcdefx")
	case 'X':
		b = p.fmtInteger(b, a.n, 16, signed, "0123456789ABCDEFX")
	case 'b':
		b = p.fmtInteger(b, a.n, 2, signed, "0123456789abcdefx")
	case 'o':
		b = p.fmtInteger(b, a.n, 8, signed, "0123456789abcdefx")
	case 'c', 'q', 'U', 'O':
		b = p.unsupported(b, verb)
	default:
		b = p.badVerb(b, verb, a)
	}
	return b
}

// floatRoom is the most bytes a float formats to with no more than 64
// digits after the point: a sign, 309 digits, a point, the digits after it,
// and an exponent. A greater precision adds its digits.
const floatRoom = 1 + 309 + 1 + 64 + 5

// fmtFloat is fmt's fmtFloat without the sharp flag. It formats v straight
// into b, then moves it into place behind its padding. Bound, it stops the
// line when floatRoom and the width are not left.
//
//noalloc:append
func (p *printer) fmtFloat(b []byte, v float64, verb byte, prec int) []byte {
	if p.f.precPresent {
		prec = p.f.prec
	}
	room := floatRoom + max(0, prec-64)
	wid := 0
	if p.f.widPresent {
		wid = p.f.wid
	}
	if p.cut || p.bound && cap(b)-len(b) < room+wid {
		p.cut = true
		return b
	}
	start := len(b)
	b = append(b, '+')
	b = strconv.AppendFloat(b, v, verb, prec, 64)
	num := b[start:]
	if num[1] == '-' || num[1] == '+' {
		num = num[1:]
	} else {
		num[0] = '+'
	}
	if p.f.space && num[0] == '+' && !p.f.plus {
		num[0] = ' '
	}
	// The number is written as lead, padding, then body: lead is a sign
	// written before zero padding, or 0.
	var lead byte
	body := num
	padByte := byte(' ')
	switch {
	case num[1] == 'I' || num[1] == 'N':
		// Infinities and NaN are never padded with zeros, and NaN has no
		// sign unless one was asked for.
		if num[1] == 'N' && !p.f.space && !p.f.plus {
			body = num[1:]
		}
	case p.f.plus || num[0] != '+':
		if p.f.zero && !p.f.minus && wid > len(num) {
			lead, body, padByte = num[0], num[1:], '0'
		}
	default:
		body = num[1:]
		if p.f.zero && !p.f.minus {
			padByte = '0'
		}
	}
	size := len(body)
	if lead != 0 {
		size++
	}
	pad := max(0, wid-size)
	from := len(b) - len(body)
	for len(b) < start+size+pad {
		b = append(b, ' ')
	}
	b = b[:start+size+pad]
	at := start + pad
	if p.f.minus {
		at = start
	} else if lead != 0 {
		at = start + 1 + pad
	}
	copy(b[at:at+len(body)], b[from:from+len(body)])
	switch {
	case p.f.minus:
		fill(b[start+len(body):], ' ')
	case lead != 0:
		b[start] = lead
		fill(b[start+1:at], padByte)
	default:
		fill(b[start:at], padByte)
	}
	return b
}

func fill(b []byte, c byte) {
	for i := range b {
		b[i] = c
	}
}

//noalloc:append
func (p *printer) fmtFloatVerb(b []byte, a *Arg, verb byte) []byte {
	v := math.Float64frombits(a.n)
	switch verb {
	case 'v':
		if p.f.sharpV {
			b = p.unsupported(b, verb)
			return b
		}
		b = p.fmtFloat(b, v, 'g', -1)
	case 'g', 'G':
		b = p.fmtFloat(b, v, verb, -1)
	case 'f', 'e', 'E':
		b = p.fmtFloat(b, v, verb, 6)
	case 'F':
		b = p.fmtFloat(b, v, 'f', 6)
	case 'b', 'x', 'X':
		b = p.unsupported(b, verb)
	default:
		b = p.badVerb(b, verb, a)
	}
	return b
}

//noalloc:append
func (p *printer) fmtBool(b []byte, a *Arg, verb byte) []byte {
	switch verb {
	case 't', 'v':
		if p.f.sharpV {
			b = p.unsupported(b, verb)
			return b
		}
		if a.n != 0 {
			b = p.padString(b, "true")
		} else {
			b = p.padString(b, "false")
		}
	default:
		b = p.badVerb(b, verb, a)
	}
	return b
}

//noalloc:append
func (p *printer) fmtBytes(b []byte, a *Arg, verb byte) []byte {
	switch verb {
	case 'v', 'd':
		if p.f.sharpV {
			b = p.unsupported(b, verb)
			return b
		}
		b = p.byte(b, '[')
		for i := 0; i < len(a.s); i++ {
			if i > 0 {
				b = p.byte(b, ' ')
			}
			b = p.fmtInteger(b, uint64(a.s[i]), 10, false, "0123456789abcdefx")
		}
		b = p.byte(b, ']')
	case 's', 'q', 'x', 'X':
		b = p.fmtString(b, a.s, verb, a)
	default:
		// fmt formats each byte with the verb, as a uint8.
		b = p.byte(b, '[')
		for i := 0; i < len(a.s); i++ {
			if i > 0 {
				b = p.byte(b, ' ')
			}
			c := Arg{n: uint64(a.s[i]), k: kindUint, name: "uint8"}
			b = p.fmtInt(b, &c, verb)
		}
		b = p.byte(b, ']')
	}
	return b
}

//noalloc:append
func (p *printer) fmtError(b []byte, a *Arg, verb byte) []byte {
	switch verb {
	case 'v', 's', 'x', 'X', 'q':
		switch {
		case p.f.sharpV:
		case a.n == errorNilPointer:
			return p.str(b, "<nil>")
		case a.n == errorPanicked:
			b = p.str(b, "%!")
			b = p.writeRune(b, p.verbRune(verb))
			b = p.str(b, "(PANIC=Error method: ")
			b = p.str(b, a.s)
			return p.byte(b, ')')
		}
	}
	if a.n == errorNil {
		switch verb {
		case 'v':
			b = p.padString(b, "<nil>")
		default:
			b = p.badVerb(b, verb, a)
		}
		return b
	}
	switch verb {
	case 'v', 's', 'x', 'X', 'q':
		if p.f.sharpV {
			b = p.unsupported(b, verb)
			return b
		}
		b = p.fmtString(b, a.s, verb, a)
	default:
		b = p.badVerb(b, verb, a)
	}
	return b
}

//noalloc:append
func (p *printer) fmtDuration(b []byte, a *Arg, verb byte) []byte {
	switch verb {
	case 'v', 's', 'q', 'x', 'X':
		if p.f.sharpV {
			b = p.unsupported(b, verb)
			return b
		}
		var buf [32]byte
		w := formatDuration(&buf, time.Duration(a.n))
		b = p.fmtString(b, unsafe.String(&buf[w], len(buf)-w), verb, a)
	default:
		b = p.fmtInt(b, a, verb)
	}
	return b
}

// printArg formats a with verb, as fmt's printArg does for its type.
//
//noalloc:append
func (p *printer) printArg(b []byte, a *Arg, verb byte) []byte {
	switch a.k {
	case kindString:
		b = p.fmtString(b, a.s, verb, a)
	case kindBytes:
		b = p.fmtBytes(b, a, verb)
	case kindInt, kindUint:
		b = p.fmtInt(b, a, verb)
	case kindFloat:
		b = p.fmtFloatVerb(b, a, verb)
	case kindBool:
		b = p.fmtBool(b, a, verb)
	case kindError:
		b = p.fmtError(b, a, verb)
	case kindDuration:
		b = p.fmtDuration(b, a, verb)
	default:
		// The zero Arg, as fmt formats a nil argument.
		if verb == 'v' {
			b = p.padString(b, "<nil>")
		} else {
			b = p.str(b, "%!")
			b = p.writeRune(b, p.verbRune(verb))
			b = p.str(b, "(<nil>)")
		}
	}
	return b
}

// badVerb writes fmt's form for a verb that does not suit a.
//
//noalloc:append
func (p *printer) badVerb(b []byte, verb byte, a *Arg) []byte {
	return p.badRune(b, p.verbRune(verb), a)
}

// badRune is badVerb for any rune, written as fmt writes it: an invalid one
// as utf8.RuneError.
//
//noalloc:append
func (p *printer) badRune(b []byte, verb rune, a *Arg) []byte {
	b = p.str(b, "%!")
	b = p.writeRune(b, verb)
	b = p.byte(b, '(')
	if a.k == kindError && a.n == 0 {
		b = p.str(b, "<nil>")
	} else {
		b = p.str(b, a.name)
		b = p.byte(b, '=')
		b = p.value(b, a)
	}
	b = p.byte(b, ')')
	return b
}

// value writes a as printArg does with %v, but a duration as an integer, as
// fmt writes a value in a bad verb's form. It calls nothing that calls
// badVerb, so no formatter calls itself, which would make the compiler take
// what is written to escape.
//
//noalloc:append
func (p *printer) value(b []byte, a *Arg) []byte {
	switch a.k {
	case kindString:
		return p.padString(b, p.truncate(a.s))
	case kindBytes:
		b = p.byte(b, '[')
		for i := 0; i < len(a.s); i++ {
			if i > 0 {
				b = p.byte(b, ' ')
			}
			b = p.fmtInteger(b, uint64(a.s[i]), 10, false, "0123456789abcdefx")
		}
		return p.byte(b, ']')
	case kindInt, kindDuration:
		return p.fmtInteger(b, a.n, 10, true, "0123456789abcdefx")
	case kindUint:
		return p.fmtInteger(b, a.n, 10, false, "0123456789abcdefx")
	case kindFloat:
		return p.fmtFloat(b, math.Float64frombits(a.n), 'g', -1)
	case kindBool:
		if a.n != 0 {
			return p.padString(b, "true")
		}
		return p.padString(b, "false")
	case kindError:
		return p.padString(b, p.truncate(a.s))
	}
	return p.padString(b, "<nil>")
}

//noalloc:append
func (p *printer) writeRune(b []byte, r rune) []byte {
	var buf [utf8.UTFMax]byte
	n := utf8.EncodeRune(buf[:], r)
	b = p.bytes(b, buf[:n])
	return b
}

// unsupported writes the form for a verb or flag this package does not do.
//
//noalloc:append
func (p *printer) unsupported(b []byte, verb byte) []byte {
	return p.unsupportedRune(b, p.verbRune(verb))
}

//noalloc:append
func (p *printer) unsupportedRune(b []byte, verb rune) []byte {
	b = p.str(b, "%!")
	b = p.writeRune(b, verb)
	b = p.str(b, "(unsupported)")
	return b
}

// parsenum is fmt's parsenum: the number at s[start:end] and where it ends.
func parsenum(s string, start, end int) (num int, isnum bool, newi int) {
	if start >= end {
		return 0, false, end
	}
	for newi = start; newi < end && '0' <= s[newi] && s[newi] <= '9'; newi++ {
		if num > 1e6 {
			return 0, false, end
		}
		num = num*10 + int(s[newi]-'0')
		isnum = true
	}
	return
}

// doPrintf is fmt's doPrintf without argument indexes and '*' widths.
//
//noalloc:append
func (p *printer) doPrintf(b []byte, format string, a []Arg) []byte {
	end := len(format)
	argNum := 0
	afterIndex := false
formatLoop:
	for i := 0; i < end; {
		lasti := i
		for i < end && format[i] != '%' {
			i++
		}
		if i > lasti {
			b = p.str(b, format[lasti:i])
		}
		if i >= end {
			break
		}
		i++
		p.f = flags{}
	simpleFormat:
		for ; i < end; i++ {
			c := format[i]
			switch c {
			case '#':
				p.f.sharp = true
			case '0':
				p.f.zero = true
			case '+':
				p.f.plus = true
			case '-':
				p.f.minus = true
			case ' ':
				p.f.space = true
			default:
				if 'a' <= c && c <= 'z' && argNum < len(a) {
					b = p.verb(b, c, &a[argNum])
					argNum++
					i++
					continue formatLoop
				}
				break simpleFormat
			}
		}
		if i < end && (format[i] == '[' || format[i] == '*') {
			b = p.unsupported(b, format[i])
			afterIndex = true
			i++
			continue
		}
		p.f.wid, p.f.widPresent, i = parsenum(format, i, end)
		if i+1 < end && format[i] == '.' {
			i++
			if i < end && (format[i] == '[' || format[i] == '*') {
				b = p.unsupported(b, format[i])
				i++
				continue
			}
			p.f.prec, p.f.precPresent, i = parsenum(format, i, end)
			if !p.f.precPresent {
				p.f.prec = 0
				p.f.precPresent = true
			}
		}
		if i >= end {
			b = p.str(b, "%!(NOVERB)")
			break
		}
		verb, size := rune(format[i]), 1
		if verb >= utf8.RuneSelf {
			verb, size = utf8.DecodeRuneInString(format[i:])
		}
		i += size
		switch {
		case verb == '%':
			b = p.byte(b, '%')
		case verb == '[' || verb == '*':
			b = p.unsupported(b, byte(verb))
			afterIndex = true
		case verb >= utf8.RuneSelf && argNum >= len(a):
			b = p.str(b, "%!")
			b = p.writeRune(b, verb)
			b = p.str(b, "(MISSING)")
		case verb >= utf8.RuneSelf:
			if p.f.minus {
				p.f.zero = false
			}
			if p.f.sharp {
				b = p.unsupportedRune(b, verb)
			} else {
				// No formatter takes it, so each writes its bad verb form.
				p.wide = verb
				b = p.printArg(b, &a[argNum], utf8.RuneSelf)
			}
			argNum++
		case argNum >= len(a):
			b = p.str(b, "%!")
			b = p.byte(b, byte(verb))
			b = p.str(b, "(MISSING)")
		default:
			b = p.verb(b, byte(verb), &a[argNum])
			argNum++
		}
	}
	if !afterIndex && argNum < len(a) {
		p.f = flags{}
		b = p.str(b, "%!(EXTRA ")
		for i := argNum; i < len(a); i++ {
			if i > argNum {
				b = p.str(b, ", ")
			}
			if a[i].k == 0 || a[i].k == kindError && a[i].n == 0 {
				b = p.str(b, "<nil>")
				continue
			}
			b = p.str(b, a[i].name)
			b = p.byte(b, '=')
			b = p.printArg(b, &a[i], 'v')
		}
		b = p.byte(b, ')')
	}
	return b
}

// verb formats a with verb under the flags parsed, as fmt's doPrintf does
// once it has the verb.
//
//noalloc:append
func (p *printer) verb(b []byte, verb byte, a *Arg) []byte {
	if p.f.minus {
		p.f.zero = false
	}
	switch verb {
	case 'v':
		p.f.sharpV, p.f.sharp = p.f.sharp, false
		p.f.plus = false
	case 'w', 'T', 'p', 'c', 'U', 'O':
		b = p.unsupported(b, verb)
		return b
	}
	if p.f.sharp {
		b = p.unsupported(b, verb)
		return b
	}
	b = p.printArg(b, a, verb)
	return b
}

// doPrint is fmt's doPrint.
//
//noalloc:append
func (p *printer) doPrint(b []byte, a []Arg) []byte {
	prevString := false
	for i := range a {
		isString := a[i].k == kindString
		if i > 0 && !isString && !prevString {
			b = p.byte(b, ' ')
		}
		p.f = flags{}
		b = p.printArg(b, &a[i], 'v')
		prevString = isString
	}
	return b
}

// doPrintln is fmt's doPrintln.
//
//noalloc:append
func (p *printer) doPrintln(b []byte, a []Arg) []byte {
	for i := range a {
		if i > 0 {
			b = p.byte(b, ' ')
		}
		p.f = flags{}
		b = p.printArg(b, &a[i], 'v')
	}
	b = p.byte(b, '\n')
	return b
}

// formatDuration is time.Duration's format.
func formatDuration(buf *[32]byte, d time.Duration) int {
	w := len(buf)
	u := uint64(d)
	neg := d < 0
	if neg {
		u = -u
	}
	if u < uint64(time.Second) {
		var prec int
		w--
		buf[w] = 's'
		w--
		switch {
		case u == 0:
			buf[w] = '0'
			return w
		case u < uint64(time.Microsecond):
			prec = 0
			buf[w] = 'n'
		case u < uint64(time.Millisecond):
			prec = 3
			w--
			copy(buf[w:], "µ")
		default:
			prec = 6
			buf[w] = 'm'
		}
		w, u = fmtFrac(buf[:w], u, prec)
		w = fmtInt(buf[:w], u)
	} else {
		w--
		buf[w] = 's'
		w, u = fmtFrac(buf[:w], u, 9)
		w = fmtInt(buf[:w], u%60)
		u /= 60
		if u > 0 {
			w--
			buf[w] = 'm'
			w = fmtInt(buf[:w], u%60)
			u /= 60
			if u > 0 {
				w--
				buf[w] = 'h'
				w = fmtInt(buf[:w], u)
			}
		}
	}
	if neg {
		w--
		buf[w] = '-'
	}
	return w
}

// fmtFrac is time's fmtFrac.
func fmtFrac(buf []byte, v uint64, prec int) (nw int, nv uint64) {
	w := len(buf)
	print := false
	for range prec {
		digit := v % 10
		print = print || digit != 0
		if print {
			w--
			buf[w] = byte(digit) + '0'
		}
		v /= 10
	}
	if print {
		w--
		buf[w] = '.'
	}
	return w, v
}

// fmtInt is time's fmtInt.
func fmtInt(buf []byte, v uint64) int {
	w := len(buf)
	if v == 0 {
		w--
		buf[w] = '0'
	} else {
		for v > 0 {
			w--
			buf[w] = byte(v%10) + '0'
			v /= 10
		}
	}
	return w
}
