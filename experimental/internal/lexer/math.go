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

package lexer

import (
	"math/big"
	"math/bits"

	"github.com/bufbuild/protocompile/internal/decimal"
	"github.com/bufbuild/protocompile/internal/ext/unicodex"
)

type parseIntResult struct {
	small        uint64
	big          *decimal.Decimal
	hasThousands bool
}

// parseInt parses an integer into a uint64 or, on overflow, into a
// [decimal.Decimal].
//
// Converting base 2, 8 or 16 to binary takes linear time, so that Decimal is
// exact. Converting base 10 takes quadratic time, so a Decimal with more than
// [decimal.Float64Digits] significant digits is approximate, see
// [decimal.Decimal.ParseLimit].
//
// This function ignores any thousands separator underscores in digits.
func parseInt(digits string, base byte) (result parseIntResult, ok bool) {
	pow2 := bits.OnesCount8(base) == 1
	var overflow bool
	var exact *big.Int
	var sig int
	for _, r := range digits {
		if r == '_' {
			result.hasThousands = true
			continue
		}

		digit, ok := unicodex.Digit(r, base)
		if !ok {
			return result, false
		}

		if sig > 0 || digit != 0 {
			sig++
		}

		if !overflow {
			// Perform arithmetic while checking for overflow.
			extra, shift := bits.Mul64(result.small, uint64(base))
			sum, carry := bits.Add64(shift, uint64(digit), 0)
			if extra == 0 && carry == 0 {
				result.small = sum
				continue
			}

			overflow = true
			if !pow2 {
				exact = new(big.Int).SetUint64(result.small)
			}
		}

		if exact == nil {
			continue
		}
		if sig > decimal.Float64Digits {
			exact = nil
			continue
		}

		exact.Mul(exact, big.NewInt(int64(base)))
		exact.Add(exact, big.NewInt(int64(digit)))
	}

	switch {
	case !overflow:
	case pow2:
		result.big = new(decimal.Decimal).ReuseInt(parsePow2(digits, base))
	case exact != nil:
		result.big = new(decimal.Decimal).ReuseInt(exact)
	default:
		result.big, _ = new(decimal.Decimal).ParseLimit(digits, decimal.Float64Digits)
	}
	return result, true
}

func parsePow2(digits string, base byte) *big.Int {
	width := bits.TrailingZeros8(base)
	words := make([]big.Word, 0, (len(digits)/bits.UintSize+1)*width)

	var word big.Word
	var n int
	for i := len(digits) - 1; i >= 0; i-- {
		digit, ok := unicodex.Digit(rune(digits[i]), base)
		if !ok {
			continue
		}

		word |= big.Word(digit) << n
		n += width
		if n >= bits.UintSize {
			words = append(words, word)
			n -= bits.UintSize
			word = big.Word(digit) >> (width - n)
		}
	}
	words = append(words, word)

	return new(big.Int).SetBits(words)
}
