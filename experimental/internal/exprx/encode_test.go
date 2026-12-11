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

package exprx_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/bufbuild/protocompile/experimental/expr"
	"github.com/bufbuild/protocompile/experimental/internal/exprx"
	"github.com/bufbuild/protocompile/experimental/internal/lexer"
	"github.com/bufbuild/protocompile/experimental/report"
	"github.com/bufbuild/protocompile/experimental/source"
	"github.com/bufbuild/protocompile/experimental/token"
)

func TestToProtoNumber(t *testing.T) {
	t.Parallel()

	tests := []struct {
		text    string
		want    float64
		invalid bool
	}{
		{text: "0.5", want: 0.5},
		{text: "0.1", want: 0.1},
		{text: "3.14", want: 3.14},
		{text: "1e-5", want: 1e-5},
		{text: "36893488147419103231", want: 0x1p65},
		{text: "1.2.3", invalid: true},
		{text: "0x", invalid: true},
		{text: "1e", invalid: true},
	}
	for _, tt := range tests {
		t.Run(tt.text, func(t *testing.T) {
			t.Parallel()

			stream := new(lexer.Lexer).Lex(source.NewFile("test", tt.text), new(report.Report))
			var tok token.Token
			for tok = range stream.All() {
				break
			}
			require.Equal(t, token.Number, tok.Kind())

			e := expr.Token{ExprContext: expr.New(stream), Token: tok}.AsAny()
			pb := exprx.ToProto(e, exprx.ToProtoOptions{OmitSpans: true}).GetToken()
			if tt.invalid {
				assert.Nil(t, pb.GetValue())
				return
			}
			assert.Equal(t, tt.want, pb.GetFloat()) //nolint:testifylint // Exact bits.
			assert.NotNil(t, pb.GetValue())
		})
	}
}
