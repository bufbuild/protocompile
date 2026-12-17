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

package unicodex_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/bufbuild/protocompile/internal/ext/unicodex"
)

func TestWriteStringEscapes(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		text  string
		want  string
		width int
	}{
		{
			name:  "carriage return",
			text:  "foo\rbar",
			want:  "foo<U+000D>bar",
			width: 14,
		},
		{
			name:  "control character",
			text:  "foo\x01bar",
			want:  "foo<U+0001>bar",
			width: 14,
		},
		{
			name:  "printable",
			text:  "foo bar",
			want:  "foo bar",
			width: 7,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			var out strings.Builder
			w := unicodex.Width{EscapeNonPrint: true, Out: &out}
			_, err := w.WriteString(test.text)
			require.NoError(t, err)
			require.Equal(t, test.want, out.String())
			require.Equal(t, test.width, w.Column)
		})
	}
}
