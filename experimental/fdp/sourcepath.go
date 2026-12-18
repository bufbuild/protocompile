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

package fdp

import (
	"slices"

	descriptorv1 "buf.build/gen/go/bufbuild/protodescriptor/protocolbuffers/go/buf/descriptor/v1"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/descriptorpb"

	"github.com/bufbuild/protocompile/experimental/ir"
	"github.com/bufbuild/protocompile/experimental/source"
	"github.com/bufbuild/protocompile/internal/ext/iterx"
)

// debug is a helper for building SourceCodeInfo.
type debug struct {
	file *ir.File

	path  []int32
	proto *descriptorpb.SourceCodeInfo
	// The source span of each location in proto.
	spans []source.Span
	extns *descriptorv1.SourceCodeInfoExtension

	commentTracker *commentTracker

	suppressed bool
}

// init initializes this debug for the given file.
func (d *debug) init(file *ir.File) {
	if d == nil {
		return
	}

	d.file = file

	d.proto = new(descriptorpb.SourceCodeInfo)
	d.extns = new(descriptorv1.SourceCodeInfoExtension)
	proto.SetExtension(
		d.proto,
		descriptorv1.E_BufSourceCodeInfoExtension, d.extns)

	d.commentTracker = new(commentTracker)
	d.commentTracker.attributeComments(file.AST().Stream().Cursor())
}

// in pushes a new path component for the duration of the function passed to
// the returned function.
func (d *debug) in(path ...int32) func(func()) {
	return func(body func()) {
		if d == nil {
			body()
			return
		}

		n := len(d.path)
		d.path = append(d.path, path...)
		body()
		d.path = d.path[:n]
	}
}

// span is like [debug.maybeComments] but it records no comments.
func (d *debug) span(s source.Spanner, path ...int32) {
	d.maybeComments(s, false, path...)
}

// comments is like [debug.maybeComments] but it always records comments.
func (d *debug) comments(s source.Spanner, path ...int32) {
	d.maybeComments(s, true, path...)
}

// maybeComments adds the source code info location based on the current path.
//
// If checking for comments, it looks at the first token of the given span for leading
// and detached leading comments, and the last token of the span for trailing comments.
//
// If the last token is fused token, for example, the closing brace of a body, }, based
// on protoc comment attribution semantics, it checks the opening brace for trailing comments.
func (d *debug) maybeComments(s source.Spanner, comments bool, path ...int32) {
	d.maybeCommentsAt(s, s, comments, path...)
}

// maybeCommentsAt is like [debug.maybeComments], but records at as the
// location's span. Comments are still attributed using s.
func (d *debug) maybeCommentsAt(s, at source.Spanner, comments bool, path ...int32) {
	if d == nil || d.suppressed {
		return
	}

	span := source.GetSpan(s)
	if span.IsZero() {
		return
	}

	loc := new(descriptorpb.SourceCodeInfo_Location)
	d.proto.Location = append(d.proto.Location, loc)

	d.spans = append(d.spans, source.GetSpan(at))
	loc.Path = append(slices.Clone(d.path), path...)
	if !comments {
		return
	}

	stream := d.file.AST().Stream()

	_, start := stream.Around(span.Start)
	leading := d.commentTracker.attributed[start.ID()]
	if leading != nil {
		if leadingComment := leading.leadingComment(); leadingComment != "" {
			loc.LeadingComments = addr(leadingComment)
		}
		if detachedComments := leading.detachedComments(); len(detachedComments) > 0 {
			loc.LeadingDetachedComments = detachedComments
		}
	}

	end, _ := stream.Around(span.End)
	// Check the start of a fused token.
	end, _ = end.StartEnd()
	trailing := d.commentTracker.attributed[end.ID()]
	if trailing != nil {
		if trailingComment := trailing.trailingComment(); trailingComment != "" {
			loc.TrailingComments = addr(trailingComment)
		}
	}
}

// extensions calls do with the Buf-specific SourceCodeInfo extensions.
func (d *debug) extensions(do func(*descriptorv1.SourceCodeInfoExtension)) {
	if d != nil && !d.suppressed {
		do(d.extns)
	}
}

// done writes the result of recording SourceCodeInfo to out and resets this
// builder.
func (d *debug) done(out **descriptorpb.SourceCodeInfo) {
	if d == nil {
		return
	}

	if iterx.Empty2(d.extns.ProtoReflect().Range) {
		proto.ClearExtension(d.proto, descriptorv1.E_BufSourceCodeInfoExtension)
	}

	file := d.file.AST().Span()
	spans := locationSpans(file.File.Text(), append(d.spans, file))
	for i, loc := range d.proto.Location {
		loc.Span = spans[i]
	}
	slices.SortStableFunc(d.proto.Location, func(a, b *descriptorpb.SourceCodeInfo_Location) int {
		return slices.Compare(a.Span, b.Span)
	})
	d.proto.Location = slices.Insert(d.proto.Location, 0, &descriptorpb.SourceCodeInfo_Location{
		Span: spans[len(spans)-1],
	})

	*out = d.proto
	*d = debug{}
}

// suppress disables recording of debug information until the returned function
// is called. Use like this:
//
//	defer d.suppress()()
func (d *debug) suppress() func() {
	if d == nil {
		return func() {}
	}
	prev := d.suppressed
	d.suppressed = true
	return func() { d.suppressed = prev }
}

// locationSpans returns the [descriptorpb.SourceCodeInfo_Location] span of
// each of spans, which must all be spans of text.
//
// A span has three or four elements: start line, start column, end line if it
// differs from the start line, and end column. Lines and columns are
// zero-based. A column counts bytes, and a tab advances it to the next
// multiple of 8.
//
// This makes one pass over text. Measuring each column from the start of its
// line takes time quadratic in the length of the line.
func locationSpans(text string, spans []source.Span) [][]int32 {
	offsets := make([]int, 0, 2*len(spans))
	for _, span := range spans {
		offsets = append(offsets, span.Start, span.End)
	}
	slices.Sort(offsets)
	offsets = slices.Compact(offsets)

	type position struct{ line, column int32 }
	positions := make(map[int]position, len(offsets))
	var pos position
	var prev int
	for _, offset := range offsets {
		for _, b := range []byte(text[prev:offset]) {
			switch b {
			case '\n':
				pos.line++
				pos.column = 0
			case '\t':
				pos.column += 8 - pos.column%8
			default:
				pos.column++
			}
		}
		prev = offset
		positions[offset] = pos
	}

	out := make([][]int32, len(spans))
	for i, span := range spans {
		start, end := positions[span.Start], positions[span.End]
		if start.line == end.line {
			out[i] = []int32{start.line, start.column, end.column}
		} else {
			out[i] = []int32{start.line, start.column, end.line, end.column}
		}
	}
	return out
}
