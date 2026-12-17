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

package source

import (
	"cmp"
	"slices"
	"strings"
	"sync"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
	_ "unsafe" // For go:linkname.

	"github.com/bufbuild/protocompile/experimental/source/length"
	"github.com/bufbuild/protocompile/internal/ext/unicodex"
)

// markInterval is the spacing in bytes of marks on a long line.
const markInterval = 256

// File is a source code file involved in a diagnostic.
//
// It contains additional book-keeping information for resolving span locations.
// Files are immutable once created.
//
// A nil *File behaves like an empty file with the path name "".
type File struct {
	path, text string

	once, markOnce sync.Once
	// A prefix sum of the line lengths of text. Given a byte offset, it is possible
	// to recover which line that offset is on by performing a binary search on this
	// list.
	//
	// Alternatively, this slice can be interpreted as the index after each \n in the
	// original file.
	lineIndex []int
	// Column checkpoints for lines longer than markInterval, sorted by offset.
	marks []mark
}

// mark records the columns at a rune boundary of a long line.
//
// The TermWidth column is recorded at widthOffset, the last offset at or
// before offset where measurement can restart. That is an offset between two
// ASCII bytes. No grapheme cluster continues across such an offset, apart
// from the \r\n that ends a line.
type mark struct {
	offset, runes, utf16 int
	widthOffset, width   int
}

// NewFile constructs a new source file.
func NewFile(path, text string) *File {
	return &File{path: path, text: text}
}

// Path returns this file's filesystem path.
//
// It doesn't need to be a real path, but it will be used to deduplicate spans
// according to their file.
func (f *File) Path() string {
	if f == nil {
		return ""
	}

	return f.path
}

// Text returns this file's textual contents.
func (f *File) Text() string {
	if f == nil {
		return ""
	}

	return f.text
}

// LineByOffset searches this index to find the line number for the line
// containing this byte offset.
//
// This operation is O(log n).
func (f *File) LineByOffset(offset int) (number int) {
	lines := f.lines()

	// Find the smallest index in c.lines such that lines[line] <= offset.
	line, exact := slices.BinarySearch(lines, offset)
	if !exact {
		line--
	}

	return line
}

// Location searches this index to build full Location information for the given
// byte offset.
//
// This operation is O(log n).
func (f *File) Location(offset int, units length.Unit) Location {
	if f == nil || offset == 0 {
		return Location{Offset: 0, Line: 1, Column: 1}
	}

	return location(f, offset, units, true)
}

// InverseLocation inverts the operation in [File.Location].
//
// line and column should be 1-indexed, and units should be the units used to
// measure the column width. If units is [TermWidth], this function panics,
// because inverting a [TermWidth] location is not supported.
//
// Out of range lines are clamped to the file, and out of range columns to the
// line, excluding its newline.
func (f *File) InverseLocation(line, column int, units length.Unit) Location {
	if f == nil || (line == 1 && column == 1) {
		return Location{Offset: 0, Line: 1, Column: 1}
	}
	if line < 1 {
		return f.Location(0, units)
	}
	if line > len(f.lines()) {
		return f.Location(len(f.text), units)
	}

	offset, clamped := inverseLocation(f, line, column, units)
	if clamped {
		return f.Location(offset, units)
	}
	return Location{Line: line, Column: column, Offset: offset}
}

// Indentation calculates the indentation some offset.
//
// Indentation is defined as the substring between the last newline in
// before the offset and the first non-Pattern_White_Space after that newline.
func (f *File) Indentation(offset int) string {
	nl := strings.LastIndexByte(f.Text()[:offset], '\n') + 1
	margin := strings.IndexFunc(f.Text()[nl:], func(r rune) bool {
		return !unicode.In(r, unicode.Pattern_White_Space)
	})
	return f.Text()[nl : nl+margin]
}

// Span is a shorthand for creating a new Span.
func (f *File) Span(start, end int) Span {
	if f == nil {
		return Span{}
	}

	return Span{f, start, end}
}

// Line returns the given line, including its trailing newline.
//
// line is expected to be 1-indexed.
func (f *File) Line(line int) string {
	start, end := f.LineOffsets(line)
	return f.text[start:end]
}

// LineOffsets returns the offsets for the given line, including its trailing
// newline.
//
// line is expected to be 1-indexed. Lines past EOF return an empty range at EOF.
func (f *File) LineOffsets(line int) (start, end int) {
	lines := f.lines()
	line = max(line, 1)
	if line > len(lines) {
		return len(f.Text()), len(f.Text())
	}
	if len(lines) == line {
		return lines[line-1], len(f.Text())
	}
	return lines[line-1], lines[line]
}

// EOF returns a Span pointing to the end-of-file.
func (f *File) EOF() Span {
	if f == nil {
		return Span{}
	}

	// Find the last non-space rune; we moor the span immediately after it.
	eof := strings.LastIndexFunc(f.Text(), func(r rune) bool {
		return !unicode.In(r, unicode.Pattern_White_Space)
	})
	if eof == -1 {
		eof = 0 // The whole file is whitespace.
	}

	return f.Span(eof+1, eof+1)
}

//go:linkname location github.com/bufbuild/protocompile/experimental/report.fileLocation
func location(f *File, offset int, units length.Unit, allowNonPrint bool) Location {
	lines := f.lines()

	// Find the smallest index in c.lines such that lines[line] <= offset.
	line, exact := slices.BinarySearch(lines, offset)
	if !exact {
		line--
	}

	start := lines[line]
	m := mark{offset: start, widthOffset: start}
	if units != length.Bytes && offset-start > markInterval {
		marks := f.lineMarks()
		i, found := slices.BinarySearchFunc(marks, offset, func(m mark, offset int) int {
			return cmp.Compare(m.offset, offset)
		})
		if !found {
			i--
		}
		if i >= 0 && marks[i].offset > start {
			m = marks[i]
		}
	}

	var column int
	switch units {
	case length.Runes:
		column = m.runes
		for range f.text[m.offset:offset] {
			column++
		}
	case length.Bytes:
		column = offset - start
	case length.UTF16:
		column = m.utf16
		for _, r := range f.text[m.offset:offset] {
			column += utf16.RuneLen(r)
		}
	case length.TermWidth:
		w := &unicodex.Width{
			EscapeNonPrint: !allowNonPrint,
		}
		// Marks measure TermWidth without escapes.
		if allowNonPrint {
			w.Column = m.width
			start = m.widthOffset
		}
		_, _ = w.WriteString(f.text[start:offset])
		column = w.Column
	}

	return Location{
		Offset: offset,
		Line:   line + 1,
		Column: column + 1,
	}
}

// inverseLocation returns the offset of line and column, and whether column
// was clamped to the line.
func inverseLocation(f *File, line, column int, units length.Unit) (offset int, clamped bool) {
	start, end := f.LineOffsets(line)
	text, ok := strings.CutSuffix(f.text[start:end], "\n")
	if ok {
		text = strings.TrimSuffix(text, "\r")
	}
	if column < 1 {
		return start, true
	}

	column--
	switch units {
	case length.Bytes:
		if column <= len(text) {
			return start + column, false
		}
	case length.Runes, length.UTF16:
		for i, r := range text {
			width := 1
			if units == length.UTF16 {
				width = utf16.RuneLen(r)
			}
			if column < width {
				return start + i, false
			}
			column -= width
		}
		if column == 0 {
			return start + len(text), false
		}
	case length.TermWidth:
		panic("protocompile/source: passed TermWidth to File.InvertLocation")
	}
	return start + len(text), true
}

func (f *File) lines() []int {
	if f == nil {
		return nil
	}

	// Compute the prefix sum on-demand.
	f.once.Do(func() {
		var next int

		// We add 1 to the return value of IndexByte because we want to work
		// with the index immediately *after* the newline byte.
		text := f.Text()
		for {
			newline := strings.IndexByte(text, '\n') + 1
			if newline == 0 {
				break
			}

			text = text[newline:]

			f.lineIndex = append(f.lineIndex, next)
			next += newline
		}

		f.lineIndex = append(f.lineIndex, next)
	})
	return f.lineIndex
}

// lineMarks returns marks every markInterval bytes on each line longer than
// markInterval.
func (f *File) lineMarks() []mark {
	f.markOnce.Do(func() {
		lines := f.lines()
		for n, start := range lines {
			end := len(f.text)
			if n+1 < len(lines) {
				end = lines[n+1]
			}
			if end-start <= markInterval {
				continue
			}

			line := f.text[start:end]
			m := mark{offset: start, widthOffset: start}
			safe := start
			for i, r := range line {
				if i > 0 && line[i-1] < utf8.RuneSelf && line[i] < utf8.RuneSelf {
					safe = start + i
				}
				if start+i-m.offset >= markInterval {
					w := &unicodex.Width{Column: m.width}
					_, _ = w.WriteString(f.text[m.widthOffset:safe])
					m.offset = start + i
					m.widthOffset = safe
					m.width = w.Column
					f.marks = append(f.marks, m)
				}
				m.runes++
				m.utf16 += utf16.RuneLen(r)
			}
		}
	})
	return f.marks
}
