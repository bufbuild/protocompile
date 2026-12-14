// Copyright 2020-2026 Buf Technologies, Inc.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//      http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package decimal

import (
	"fmt"
	"math"
	"math/big"
	"math/bits"
	"strconv"

	"github.com/bufbuild/protocompile/internal/ext/bigx"
	"github.com/bufbuild/protocompile/internal/ext/bitsx"
	"github.com/bufbuild/protocompile/internal/ext/stringsx"
	"github.com/bufbuild/protocompile/internal/ext/unicodex"
)

// Float64Digits is a digit limit for [Decimal.ParseLimit] at which a parsed
// value rounds to the same float64 as the exact input.
//
// A midpoint between adjacent float64 values has at most 768 significant
// decimal digits, and 800 leaves a margin. No midpoint lies strictly between
// the kept digits and the same digits followed by a nonzero tail. Only whether
// ParseLimit dropped nonzero digits matters.
//
// For hexadecimal floats, 800 digits are 3200 bits, far more than the 53-bit
// significand of a float64.
const Float64Digits = 800

// Parse parses a decimal value from the given string, without losing precision.
//
// We support the following formats. Below, d is a decimal digit and h is a hex
// digit. ± is optional and may be one of + or -. d.ddd/h.hhh also allows ddd,
// ddd. (equivalent to ddd.0) and .ddd (equivalent to 0.ddd). 0x may also be
// spelled 0X.
//
// * ±d.ddd - decimal mantissa.
// * ±d.ddde±dd, ±d.dddE±dd - decimal mantissa, decimal exponent.
// * ±d.dddp±dd, ±d.dddP±dd - decimal mantissa, binary exponent.
// * ±0xh.hhh - hex mantissa, binary exponent.
// * ±0xh.hhhp±dd, ±0xh.hhhP±dd - hex mantissa, binary exponent.
//
// Underscores may be interspersed adjacent to any digit, and are ignored.
//
// Parsing takes time quadratic in the length of s. Use [Decimal.ParseLimit]
// for untrusted input.
//
// If z is not nil, its storage is re-used for this parse.
func (z *Decimal) Parse(s string) (*Decimal, error) {
	return z.ParseLimit(s, math.MaxInt)
}

// ParseLimit is like [Decimal.Parse], but keeps at most maxDigits significant
// mantissa digits. For a fixed maxDigits, it takes time linear in the length
// of s.
//
// If any dropped digit is nonzero, ParseLimit appends a single nonzero digit
// in place of the dropped digits, so the mantissa may have maxDigits+1 digits.
// When maxDigits is at least [Float64Digits], the result rounds to the same
// float64 as the exact value. [Decimal.IsInt], [Decimal.Int] and formatted
// output may still differ from the exact value.
func (z *Decimal) ParseLimit(s string, maxDigits int) (*Decimal, error) {
	if s == "" {
		return z, syntaxf("empty input")
	}

	z.SetZero()

	i := 0
	switch s[0] {
	case '-':
		z.SetNegative(true)
		fallthrough
	case '+':
		i++
	}

	base := 10
	places := 1 // Number of places in base that a digit corresponds to.
	if len(s)-i >= 2 && s[i] == '0' && (s[i+1] == 'x' || s[i+1] == 'X') {
		base = 16
		i += 2
		places = 4 // 0xf normalizes to 0x0.fp+4
		z.flags |= base2
	}

	// Consume the mantissa. There's three different kinds of mantissas:
	// dddd0000, ddd.ddddd000 or 0.000dddd. In the former cases, we don't care
	// about the trailing zeros in the mantissa, because both normalize to
	// d.ddddd, where the trailing zeros get eliminated. In the latter, we
	// *also* do not care about leading zeros, because we normalize to d.ddddd.
	// In all cases, leading/trailing zeros come from the exponent. However, in
	// case 1, we do need to record the contribution of those zeros to the
	// exponent.
	var dot, nonzero, dropped bool
	var sig int
	stop := len(s)
	skip := 0
mant:
	for ; i < stop; i++ {
		b := s[i]
		switch b {
		case '_':
			continue
		case '.':
			if dot {
				return z, syntaxf("extra decimal dot")
			}
			dot = true

			// If we have a decimal dot, we need to avoid trailing zeros.
			// We look ahead now to figure out where that is going to be, so
			// we can avoid redundant multiplications.
			//
			// After this loop, s[skip] either the end of the string or the
			// start of the exponent.
			skip = i
		lookahead:
			for ; skip < len(s); skip++ {
				switch s[skip] {
				case 'e', 'E':
					if base == 10 {
						break lookahead
					}
				case 'p', 'P':
					break lookahead
				}
			}

			// Back up from skip, counting trailing zeros.
			stop = skip
			for ; stop > 0; stop-- {
				switch s[stop-1] {
				case '0', '_':
					continue
				}
				break
			}

			continue

			// If we spot an exponent we're done with the mantissa.
		case 'e', 'E':
			if base == 10 {
				break mant
			}
		case 'p', 'P':
			break mant
		}

		d, ok := unicodex.Digit(rune(b), byte(base))
		if !ok {
			r, _ := stringsx.Rune(s, i)
			return z, syntaxf("unrecognized rune: %c", r)
		}

		places := places
		if !nonzero && d != 0 {
			nonzero = true

			if base == 16 && !dot {
				// For the first nonzero digit in hex, we need places to be
				// the bit length of the digit. This ensures that, for example,
				// 0x1 has exponent 1, not 4.
				places = bits.Len(uint(d))
			} else if base == 16 {
				// After the dot, the first nonzero digit's leading zero bits
				// count against the exponent: 0x0.1 is 0x0.8p-3.
				z.exp -= int32(4 - bits.Len(uint(d)))
			}
		}

		if !dot && nonzero {
			z.exp += int32(places)
		} else if dot && !nonzero {
			z.exp -= int32(places)
		}

		if !nonzero {
			continue
		}
		if sig == maxDigits {
			dropped = dropped || d != 0
			continue
		}
		sig++

		m := z.get()
		m = bigx.FMAScalar(m, m, big.Word(base), big.Word(d))
		z.set(m)
	}

	if dropped {
		m := z.get()
		m = bigx.FMAScalar(m, m, big.Word(base), 1)
		z.set(m)
	}

	if skip > 0 {
		i = skip
	}

	if base == 16 {
		// Need to eliminate potential trailing zeros. For example, 0x2 will
		// have a trailing zero.
		m := z.get()
		tz := bigx.TrailingZeros(m)
		z.set(bigx.Shr(m, m, uint(tz)))
	}

	switch len(s) - i {
	case 0:
		return z, nil
	case 1:
		return z, syntaxf("expected exponent")
	}

	if s[i] == 'p' || s[i] == 'P' {
		z.flags |= base2
	}
	i++

	expSign := 1
	switch s[i] {
	case '-':
		expSign = -1
		fallthrough
	case '+':
		i++
	}
	if i == len(s) {
		return z, nil
	}

	var exp int
	for ; i < len(s); i++ {
		b := s[i]
		if b == '_' {
			continue
		}

		d, ok := unicodex.Digit(rune(b), byte(base))
		if !ok {
			r, _ := stringsx.Rune(s, i)
			return z, syntaxf("unrecognized rune: %c", r)
		}

		// If the exponent overflows, we snap to an appropriate infinity.
		exp = bitsx.MulSaturate(exp, 10)
		exp = bitsx.AddSaturate(exp, int(d))
	}

	exp *= expSign
	exp = bitsx.AddSaturate(exp, int(z.exp))
	if exp > math.MaxInt32 || exp < math.MinInt32 {
		neg := z.flags & sign
		z.SetZero()
		if exp > 0 {
			z.flags |= inf
		}
		z.flags |= neg
		return z, &parseError{err: strconv.ErrRange}
	}

	z.exp = int32(exp)

	return z, nil
}

// parseError is returned by [Parse] on failure.
type parseError struct {
	message string
	err     error
}

func (p *parseError) Error() string {
	if p.message == "" {
		return fmt.Sprintf("Decimal.Parse: %s", p.err)
	}
	return fmt.Sprintf("Decimal.Parse: %s: %s", p.err, p.message)
}

func (p *parseError) Unwrap() error {
	return p.err
}

func syntaxf(format string, args ...any) error {
	return &parseError{
		message: fmt.Sprintf(format, args...),
		err:     strconv.ErrSyntax,
	}
}
