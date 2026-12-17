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

package bigx

import (
	"math"
	"math/big"
	"math/rand/v2"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestLog10Pow2(t *testing.T) {
	t.Parallel()

	// log10(2) to 200 bits.
	log10Of2, _, err := big.ParseFloat(
		"0.30102999566398119521373889472449302676818988146210854131",
		10, 200, big.ToNearestEven,
	)
	if err != nil {
		t.Fatal(err)
	}

	constant := new(big.Int).SetUint64(log10Of2Hi)
	constant.Lsh(constant, 64).Or(constant, new(big.Int).SetUint64(log10Of2Lo))
	scaled, _ := new(big.Float).SetMantExp(log10Of2, 128).Int(nil)
	assert.Zero(t, scaled.Cmp(constant), "constant = %x, want %x", constant, scaled)

	want := func(n int) int {
		p := new(big.Float).SetPrec(200).SetInt64(int64(n))
		i, _ := p.Mul(p, log10Of2).Int(nil)
		return int(i.Int64())
	}

	ns := []int{
		-1, 0, 1, 2, 3, 4, 9, 10, 63, 64, 1000,
		// n*log10(2) is just below an integer. A float64 product rounds up
		// to that integer.
		146964308, 293928616, 345060773, 492025081,
		587857232, 638989389, 690121546, 734821540,
		math.MaxInt32,
	}
	if math.MaxInt > math.MaxInt32 {
		// The n < 2^63 with the smallest fractional part of n*log10(2).
		closest := int64(4415969241540963378)
		ns = append(ns, int(closest), math.MaxInt)
	}
	rng := rand.New(rand.NewPCG(1, 2))
	for range 1000 {
		ns = append(ns, int(rng.Int64N(math.MaxInt)))
	}

	for _, n := range ns {
		if n < 0 {
			assert.Equal(t, 0, log10Pow2(n), "n = %d", n)
			continue
		}
		assert.Equal(t, want(n), log10Pow2(n), "n = %d", n)
	}
}

func TestLog10(t *testing.T) {
	t.Parallel()

	check := func(x *big.Int) {
		t.Helper()
		want := len(x.String()) - 1
		assert.Equal(t, want, Log10(x.Bits()), "x = %v", x)
	}

	check(new(big.Int))
	ten := big.NewInt(10)
	pow := big.NewInt(1)
	for range 400 {
		check(pow)
		check(new(big.Int).Sub(pow, big.NewInt(1)))
		check(new(big.Int).Add(pow, big.NewInt(1)))
		pow.Mul(pow, ten)
	}
	pow.SetInt64(1)
	for range 1500 {
		check(pow)
		check(new(big.Int).Sub(pow, big.NewInt(1)))
		pow.Lsh(pow, 1)
	}
}
