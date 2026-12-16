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

package ast_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/bufbuild/protocompile/experimental/ast"
	"github.com/bufbuild/protocompile/experimental/parser"
	"github.com/bufbuild/protocompile/experimental/report"
	"github.com/bufbuild/protocompile/experimental/source"
)

func TestInsertFromOtherFilePanics(t *testing.T) {
	t.Parallel()

	const mixPanic = `protocompile/ast: attempt to mix different contexts: "ours.proto" vs "theirs.proto"`

	parse := func(path string) *ast.File {
		text := "option a = [1, 2];\noption b = {x: 1};\n"
		file, _ := parser.Parse(path, source.NewFile(path, text), new(report.Report))
		require.NotNil(t, file)
		return file
	}
	value := func(file *ast.File, n int) ast.ExprAny {
		return file.Decls().At(n).AsDef().AsOption().Value
	}

	t.Run("decls", func(t *testing.T) {
		t.Parallel()
		ours, theirs := parse("ours.proto"), parse("theirs.proto")
		decl := theirs.Decls().At(0)
		assert.PanicsWithValue(t, mixPanic, func() { ours.Decls().Insert(0, decl) })
	})
	t.Run("array", func(t *testing.T) {
		t.Parallel()
		ours, theirs := parse("ours.proto"), parse("theirs.proto")
		elem := value(theirs, 0).AsArray().Elements().At(0)
		assert.PanicsWithValue(t, mixPanic, func() { value(ours, 0).AsArray().Elements().Insert(0, elem) })
	})
	t.Run("dict", func(t *testing.T) {
		t.Parallel()
		ours, theirs := parse("ours.proto"), parse("theirs.proto")
		field := value(theirs, 1).AsDict().Elements().At(0)
		assert.PanicsWithValue(t, mixPanic, func() { value(ours, 1).AsDict().Elements().Insert(0, field) })
	})
}
