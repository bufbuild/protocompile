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

package parser

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/bufbuild/protocompile/reporter"
)

func TestProto3OptionalSyntheticOneofNames(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name     string
		contents string
		expected []string
	}{
		{
			name:     "unique field name",
			contents: `syntax = "proto3"; message Foo { optional string s = 1; }`,
			expected: []string{"_s"},
		},
		{
			name: "existing names use protoc algorithm",
			contents: `syntax = "proto3"; message Foo {
				string _s = 1;
				string X_s = 2;
				optional string s = 3;
			}`,
			expected: []string{"XX_s"},
		},
		{
			name: "duplicate field names use short unique names",
			contents: `syntax = "proto3"; message Foo {
				optional string s = 1;
				optional string s = 2;
				optional string s = 3;
			}`,
			expected: []string{"_s_0", "_s_1", "_s_2"},
		},
		{
			name: "duplicate field names skip existing names",
			contents: `syntax = "proto3"; message Foo {
				optional string s = 1;
				optional string s = 2;
				string _s_0 = 3;
			}`,
			expected: []string{"_s_1", "_s_2"},
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			handler := reporter.NewHandler(nil)
			ast, err := Parse("test.proto", strings.NewReader(testCase.contents), handler)
			require.NoError(t, err)

			result, err := ResultFromAST(ast, true, handler)
			require.NoError(t, err)

			messages := result.FileDescriptorProto().GetMessageType()
			require.Len(t, messages, 1)

			var actual []string
			for _, oneof := range messages[0].GetOneofDecl() {
				actual = append(actual, oneof.GetName())
			}
			require.Equal(t, testCase.expected, actual)
		})
	}
}
