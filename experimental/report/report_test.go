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

package report_test

import (
	"math"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	"github.com/bufbuild/protocompile/experimental/report"
	compilerpb "github.com/bufbuild/protocompile/internal/gen/buf/compiler/v1alpha1"
)

func TestAppendFromProtoOffsets(t *testing.T) {
	t.Parallel()

	const text = `syntax = "proto3";`

	tests := []struct {
		name       string
		annotation *compilerpb.Diagnostic_Annotation
		want       string
	}{
		{
			name:       "ok",
			annotation: &compilerpb.Diagnostic_Annotation{Start: 0, End: 6, Edits: []*compilerpb.Diagnostic_Edit{{Start: 1, End: 6}}},
		},
		{
			name:       "edit past snippet",
			annotation: &compilerpb.Diagnostic_Annotation{Start: 0, End: 6, Edits: []*compilerpb.Diagnostic_Edit{{Start: 0, End: 7}}},
			want:       "protocompile/report: out-of-bounds edit for diagnostic[0].annotation[0].edit[0]: [0:7]",
		},
		{
			name:       "edit start after end",
			annotation: &compilerpb.Diagnostic_Annotation{Start: 0, End: 6, Edits: []*compilerpb.Diagnostic_Edit{{Start: 5, End: 1}}},
			want:       "protocompile/report: out-of-bounds edit for diagnostic[0].annotation[0].edit[0]: [5:1]",
		},
		{
			name:       "edit offsets wider than int32",
			annotation: &compilerpb.Diagnostic_Annotation{Start: 0, End: 6, Edits: []*compilerpb.Diagnostic_Edit{{Start: math.MaxUint32, End: math.MaxUint32}}},
			want:       "protocompile/report: out-of-bounds edit for diagnostic[0].annotation[0].edit[0]: [4294967295:4294967295]",
		},
		{
			name:       "span wider than int32",
			annotation: &compilerpb.Diagnostic_Annotation{Start: math.MaxUint32, End: math.MaxUint32},
			want:       "protocompile/report: out-of-bounds span for diagnostic[0].annotation[0]: [4294967295:4294967295]",
		},
		{
			name:       "file index wider than int32",
			annotation: &compilerpb.Diagnostic_Annotation{File: math.MaxUint32, Start: 0, End: 6},
			want:       "protocompile/report: invalid file index for diagnostic[0].annotation[0]: 4294967295",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			in := &compilerpb.Report{
				Files: []*compilerpb.Report_File{{Path: "foo.proto", Text: []byte(text)}},
				Diagnostics: []*compilerpb.Diagnostic{{
					Message:     "bad syntax",
					Level:       compilerpb.Diagnostic_LEVEL_ERROR,
					Annotations: []*compilerpb.Diagnostic_Annotation{test.annotation},
				}},
			}

			r := new(report.Report)
			err := r.AppendFromProto(func(m proto.Message) error {
				proto.Merge(m, in)
				return nil
			})
			if test.want == "" {
				require.NoError(t, err)
				_, _, _ = report.Renderer{}.RenderString(r)
				return
			}
			require.EqualError(t, err, test.want)
		})
	}
}
