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

package ir

import (
	"fmt"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/bufbuild/protocompile/experimental/ast"
	"github.com/bufbuild/protocompile/experimental/ast/predeclared"
	"github.com/bufbuild/protocompile/experimental/ast/syntax"
	"github.com/bufbuild/protocompile/experimental/id"
	"github.com/bufbuild/protocompile/experimental/internal/erredition"
	"github.com/bufbuild/protocompile/experimental/internal/taxa"
	"github.com/bufbuild/protocompile/experimental/ir/presence"
	"github.com/bufbuild/protocompile/experimental/report"
	"github.com/bufbuild/protocompile/experimental/report/rtags"
	"github.com/bufbuild/protocompile/experimental/seq"
	"github.com/bufbuild/protocompile/experimental/source"
	"github.com/bufbuild/protocompile/experimental/token"
	"github.com/bufbuild/protocompile/experimental/token/keyword"
	"github.com/bufbuild/protocompile/internal"
	"github.com/bufbuild/protocompile/internal/cases"
	"github.com/bufbuild/protocompile/internal/ext/cmpx"
	"github.com/bufbuild/protocompile/internal/ext/iterx"
	"github.com/bufbuild/protocompile/internal/ext/mapsx"
	"github.com/bufbuild/protocompile/internal/ext/slicesx"
	"github.com/bufbuild/protocompile/internal/intern"
	"github.com/bufbuild/protocompile/internal/tags"
)

var asciiIdent = regexp.MustCompile(`^[a-zA-Z_][0-9a-zA-Z_]*$`)

// diagnoseUnusedImports generates diagnostics for each unused import.
func diagnoseUnusedImports(f *File, r *report.Report) {
	for imp := range seq.Values(f.Imports()) {
		if imp.Used {
			continue
		}

		r.Warnf("unused import %s", imp.Decl.ImportPath().AsLiteral().Text()).Apply(
			report.Snippet(imp.Decl),
			report.SuggestEdits(imp.Decl, "delete it", report.Edit{
				Start: 0, End: imp.Decl.Span().Len(),
			}),
			report.Helpf("no symbols from this file are referenced"),
			report.Tag(rtags.UnusedImport),
		)
	}
}

// validateConstraints validates miscellaneous constraints that depend on the
// whole IR being constructed properly.
func validateConstraints(f *File, r *report.Report) {
	validateFileOptions(f, r)
	validateNamingStyle(f, r)

	for ty := range seq.Values(f.AllTypes()) {
		validateReservedNames(ty, r)
		validateVisibility(ty, r)
		validateProtoLimits(ty, r)
		switch {
		case ty.IsEnum():
			validateEnum(ty, r)

		case ty.IsMessageSet():
			validateMessageSet(ty, r)
			validateExtensionDeclarations(ty, r)

		case ty.IsMessage():
			for oneof := range seq.Values(ty.Oneofs()) {
				validateOneof(oneof, r)
			}
			validateExtensionDeclarations(ty, r)
		}

		for rr := range seq.Values(ty.ExtensionRanges()) {
			validateExtensionRange(rr, r)
		}
	}

	for m := range f.AllMembers() {
		// https://protobuf.com/docs/language-spec#field-option-validation
		validatePacked(m, r)
		validateCType(m, r)
		validateLazy(m, r)
		validateJSType(m, r)
		validateDefault(m, r)

		validatePresence(m, r)
		validateClosedEnumUse(m, r)
		validateUTF8(m, r)
		validateMessageEncoding(m, r)

		// NOTE: extensions already cannot be map fields, so we don't need to
		// validate them.
		if m.IsExtension() && !m.IsMap() {
			extendee := m.Container()
			if extendee.IsMessageSet() {
				validateMessageSetExtension(m, r)
			}

			validateDeclaredExtension(m, r)
		}
	}

	i := 0
	for p := range f.arenas.messages.Values() {
		i++
		m := id.WrapRaw(f, id.ID[MessageValue](i), p)
		for v := range m.Fields() {
			// This is a simple way of picking up all of the option values
			// without tripping over custom defaults, which we explicitly should
			// *not* validate.
			validateUTF8Values(v, r)
			validateGroupKeys(v, r)
		}
	}

	for e := range seq.Values(f.AllExtends()) {
		validateExtend(e, r)
	}
}

func validateEnum(ty Type, r *report.Report) {
	builtins := ty.Context().builtins()

	if ty.Members().Len() == 0 {
		r.Errorf("%s must define at least one value", taxa.EnumType).Apply(
			report.Snippet(ty.AST()),
		)
		return
	}

	// Check if allow_alias is actually used. This does not happen in
	// lower_numbers.go because we want to be able to include the allow_alias
	// option span in the diagnostic.
	if ty.AllowsAlias() {
		// Check to see if there are at least two enum values with the same
		// number.
		var hasAlias bool
		numbers := make(map[int32]struct{})
		for member := range seq.Values(ty.Members()) {
			if !mapsx.AddZero(numbers, member.Number()) {
				hasAlias = true
				break
			}
		}

		if !hasAlias {
			option := ty.Options().Field(builtins.AllowAlias)
			r.Errorf("`%s` requires at least one aliasing %s", option.Field().Name(), taxa.EnumValue).Apply(
				report.Snippet(option.OptionSpan()),
			)
		}
	}

	first := ty.Members().At(0)
	if first.Number() != 0 && !ty.IsClosedEnum() {
		// Figure out why this enum is open.
		feature := ty.FeatureSet().Lookup(builtins.FeatureEnum)
		why := feature.Value().ValueAST().Span()
		if feature.IsDefault() {
			why = ty.Context().AST().Syntax().Value().Span()
		}

		r.Errorf("first value of open enum must be zero").Apply(
			report.Snippet(first.AST().Value()),
			report.PageBreak,
			report.Snippetf(why, "this makes `%s` an open enum", ty.FullName()),
			report.Helpf("open enums must define a zero value, and it must be the first one"),
		)
	}

	validateEnumValueNames(ty, r)
	validateEnumValueJSON(ty, r)
}

// enumValueJSON returns the (pb.enumvalue.json).string option on an enum
// value. An empty (pb.enumvalue.json) = {} is treated as unset.
func enumValueJSON(m Member) Value {
	ids := &m.Context().session.builtins
	for option := range m.Options().Fields() {
		if option.Field().InternedFullName() != ids.EnumValueJSON {
			continue
		}
		for str := range option.AsMessage().Fields() {
			if str.Field().InternedFullName() == ids.EnumValueJSONString {
				return str
			}
		}
	}
	return Value{}
}

// validateEnumValueJSON validates custom JSON strings set with
// (pb.enumvalue.json).string, following protoc's rules.
func validateEnumValueJSON(ty Type, r *report.Report) {
	custom := false
	for member := range seq.Values(ty.Members()) {
		if !enumValueJSON(member).IsZero() {
			custom = true
			break
		}
	}
	if !custom {
		return
	}

	type entry struct {
		member Member
		span   source.Spanner
	}
	names := make(map[string]entry)
	primaries := make(map[int32]Member)

	insert := func(name string, member Member, span source.Spanner) {
		prev, ok := names[name]
		if !ok {
			names[name] = entry{member, span}
			return
		}
		if prev.member != member && prev.member.Number() != member.Number() {
			r.Errorf("JSON name `%s` is used by multiple %ss", name, taxa.EnumValue).Apply(
				report.Snippetf(span, "used here"),
				report.Snippetf(prev.span, "previously used here"),
				report.Helpf("only aliases of the same number may share a JSON name"),
			)
		}
	}

	for member := range seq.Values(ty.Members()) {
		str := enumValueJSON(member)
		name, custom := str.AsString()

		var span source.Spanner
		if custom {
			span = str.ValueAST()
			if strings.ContainsRune(name, 0) {
				r.Errorf("custom JSON name cannot contain NUL bytes").Apply(
					report.Snippet(span),
				)
			}

			// A custom name that is a number would be ambiguous with the
			// number of a different value.
			n, err := strconv.ParseInt(strings.Trim(name, " \t\n\v\f\r"), 10, 32)
			if err == nil && int32(n) != member.Number() {
				r.Errorf("custom JSON name `%s` is a number that does not match", name).Apply(
					report.Snippetf(span, "this is `%d`", n),
					report.Snippetf(member.AST().Value(), "but the value's number is `%d`", member.Number()),
				)
			}
		}

		if ty.AllowsAlias() {
			if primary, ok := primaries[member.Number()]; !ok {
				primaries[member.Number()] = member
			} else {
				primaryName, primaryHas := enumValueJSON(primary).AsString()
				if primaryHas != custom || primaryName != name {
					r.Errorf("aliases must have the same custom JSON name").Apply(
						report.Snippetf(member.AST().Name(), "this has %s", describeJSONName(name, custom)),
						report.Snippetf(primary.AST().Name(), "but this has %s", describeJSONName(primaryName, primaryHas)),
					)
				}
			}
		}

		insert(member.Name(), member, member.AST().Name())
		if custom {
			insert(name, member, span)
		}
	}
}

func describeJSONName(name string, ok bool) string {
	if !ok {
		return "no custom JSON name"
	}
	return fmt.Sprintf("custom JSON name `%s`", name)
}

// validateEnumValueNames checks that enum values don't collide after
// prefix stripping and case normalization. Protoc strips the enum type
// name prefix and normalizes to PascalCase to ensure generated code
// in languages with proper enum scoping (Java, Swift, C#) won't have
// duplicate names.
func validateEnumValueNames(ty Type, r *report.Report) {
	builtins := ty.Context().builtins()
	jsonFormat, _ := ty.FeatureSet().Lookup(builtins.FeatureJSON).Value().AsInt()
	strict := jsonFormat == tags.FeatureSet_JsonFormat_Allow

	type seen struct {
		member Member
		canon  string
	}
	canonical := make(map[string]seen)

	for member := range seq.Values(ty.Members()) {
		name := canonicalEnumValueName(member.Name(), ty.Name())
		prev, ok := canonical[name]
		if !ok {
			canonical[name] = seen{member, name}
			continue
		}
		if prev.member.Number() == member.Number() {
			// allow_alias: same number means not a real collision.
			continue
		}

		r.SoftError(strict, errEnumValueConflict{
			first: prev.member, second: member,
			enumName:      ty.Name(),
			canonicalName: name,
		})
	}
}

// canonicalEnumValueName computes the canonical name for an enum value
// by stripping the enum type name prefix and converting to PascalCase
// with naive (underscore-only) word splitting.
func canonicalEnumValueName(enumValueName, enumName string) string {
	suffix := internal.TrimPrefix(enumValueName, enumName)
	return cases.Converter{Case: cases.Pascal, NaiveSplit: true}.Convert(suffix)
}

// errEnumValueConflict diagnoses a collision between two enum values
// whose canonical names (after prefix stripping and case normalization)
// are the same.
type errEnumValueConflict struct {
	first, second Member
	enumName      string
	canonicalName string
}

func (e errEnumValueConflict) Diagnose(d *report.Diagnostic) {
	d.Apply(report.Message("%ss have the same name with the `%s` prefix removed",
		e.first.noun(), e.enumName))
	d.Apply(
		report.Snippetf(e.second.AST().Name(), "this also implies that name"),
		report.Snippetf(e.first.AST().Name(), "this implies canonical name `%s`", e.canonicalName),
	)
}

func validateFileOptions(f *File, r *report.Report) {
	builtins := f.builtins()

	// https://protobuf.com/docs/language-spec#option-validation
	javaUTF8 := f.Options().Field(builtins.JavaUTF8)
	if !javaUTF8.IsZero() && f.Syntax().IsEdition() {
		want := "DEFAULT"
		if b, _ := javaUTF8.AsBool(); b {
			want = "VERIFY"
		}

		r.Errorf("cannot set `%s` in %s", javaUTF8.Field().Name(), taxa.EditionMode).Apply(
			report.Snippet(javaUTF8.KeyAST()),
			javaUTF8.suggestEdit("features.(pb.java).utf8_validation", want, "replace with `features.(pb.java).utf8_validation`"),
		)
	}

	javaMultipleFiles := f.Options().Field(builtins.JavaMultipleFiles)
	if !javaMultipleFiles.IsZero() && f.Syntax() >= syntax.Edition2024 {
		want := "YES"
		if b, _ := javaMultipleFiles.AsBool(); !b {
			want = "NO"
		}

		r.Error(erredition.TooNew{
			Current:       f.Syntax(),
			Decl:          f.AST().Syntax(),
			Deprecated:    syntax.Edition2023,
			Removed:       syntax.Edition2024,
			RemovedReason: "`java_multiple_files` has been replaced with `features.(pb.java).nest_in_file_class`",
			What:          javaMultipleFiles.Field().Name(),
			Where:         javaMultipleFiles.KeyAST(),
		}).Apply(javaMultipleFiles.suggestEdit("features.(pb.java).nest_in_file_class", want, "replace with `features.(pb.java).nest_in_file_class`"))
	}

	optimize := f.Options().Field(builtins.OptimizeFor)
	if v, _ := optimize.AsInt(); v != tags.FileOptions_OptimizeMode_LiteRuntime {
		for imp := range seq.Values(f.Imports()) {
			impOptimize := imp.Options().Field(builtins.OptimizeFor)
			if v, _ := impOptimize.AsInt(); v == tags.FileOptions_OptimizeMode_LiteRuntime {
				r.Errorf("`LITE_RUNTIME` file imported in non-`LITE_RUNTIME` file").Apply(
					report.Snippet(imp.Decl.ImportPath()),
					report.Snippetf(optimize.ValueAST(), "optimization level set here"),
					report.Snippetf(impOptimize.ValueAST(), "`%s` set as `LITE_RUNTIME` here", path.Base(imp.Path())),
					report.Helpf("files using `LITE_RUNTIME` compile to types that use `MessageLite` or "+
						"equivalent in some runtimes, which ordinary message types cannot depend on"),
				)
			}
		}
	}

	defaultPresence := f.FeatureSet().Lookup(builtins.FeaturePresence).Value()
	if v, _ := defaultPresence.AsInt(); v == tags.FeatureSet_FieldPresence_LegacyRequired {
		r.Errorf("cannot set `LEGACY_REQUIRED` at the file level").Apply(
			report.Snippet(defaultPresence.ValueAST()),
		)
	}
}

func validateReservedNames(ty Type, r *report.Report) {
	seen := intern.Map[[]source.Spanner]{}

	for name := range seq.Values(ty.ReservedNames()) {
		seen[name.InternedName()] = append(seen[name.InternedName()], name.AST())

		member := ty.MemberByInternedName(name.InternedName())
		if member.IsZero() {
			continue
		}

		r.Errorf("use of reserved %s name", member.noun()).Apply(
			report.Snippet(member.AST().Name()),
			report.Snippetf(name.AST(), "`%s` reserved here", member.Name()),
		)
	}

	for id, spans := range seen {
		if len(spans) == 1 {
			continue
		}

		name := ty.Context().session.intern.Value(id)
		what := taxa.FieldName
		if ty.IsEnum() {
			what = taxa.EnumValue
		}

		d := r.Errorf("%s `%s` reserved more than once", what, name).Apply(report.Snippet(spans[0]))
		for _, span := range spans[1:] {
			d.Apply(report.Snippetf(span, "`%s` also reserved here", name))
		}
	}
}

func validateOneof(oneof Oneof, r *report.Report) {
	if oneof.Members().Len() == 0 {
		r.Errorf("oneof must define at least one member").Apply(
			report.Snippet(oneof.AST()),
		)
	}
}

func validateExtensionRange(rr ReservedRange, r *report.Report) {
	if rr.Context().Syntax() != syntax.Proto3 {
		return
	}

	r.Errorf("%s in \"proto3\"", taxa.Extensions).Apply(
		report.Snippet(rr.AST()),
		report.PageBreak,
		report.Snippetf(rr.Context().AST().Syntax().Value(), "\"proto3\" specified here"),
		report.Helpf("extension numbers cannot be reserved in \"proto3\""),
	)
}

func validateExtend(extend Extend, r *report.Report) {
	if extend.Extensions().Len() == 0 {
		r.Errorf("%s must declare at least one %s", taxa.Extend, taxa.Extension).Apply(
			report.Snippet(extend.AST()),
		)
	}

	if extend.Context().Syntax() != syntax.Proto3 {
		return
	}

	builtins := extend.Context().builtins()
	if slicesx.Among(extend.Extendee(),
		builtins.FileOptions.Element(),
		builtins.MessageOptions.Element(),
		builtins.FieldOptions.Element(),
		builtins.RangeOptions.Element(),
		builtins.OneofOptions.Element(),
		builtins.EnumOptions.Element(),
		builtins.EnumValueOptions.Element(),
		builtins.ServiceOptions.Element(),
		builtins.MethodOptions.Element(),
	) {
		return
	}

	r.Error(errTypeConstraint{
		want: "built-in options message",
		got:  extend.Extendee(),
		decl: extend.AST().Type(),
	}).Apply(
		report.PageBreak,
		report.Snippetf(extend.Context().AST().Syntax().Value(), "\"proto3\" specified here"),
		report.Helpf("extendees in \"proto3\" files are restricted to extending `google.protobuf.*Options` message types"),
	)
}

func validateMessageSet(ty Type, r *report.Report) {
	f := ty.Context()
	builtins := ty.Context().builtins()

	if f.Syntax() == syntax.Proto3 {
		r.Errorf("%s are not supported", taxa.MessageSet).Apply(
			report.Snippetf(ty.Options().Field(builtins.MessageSet).KeyAST(), "declared as message set here"),
			report.Snippet(ty.AST().Stem()),
			report.PageBreak,
			report.Snippetf(f.AST().Syntax().Value(), "\"proto3\" specified here"),
			report.Helpf("%ss cannot be defined in \"proto3\" only", taxa.MessageSet),
			report.Helpf("%ss are not implemented correctly in most Protobuf implementations", taxa.MessageSet),
		)
		return
	}

	ok := true

	for member := range seq.Values(ty.Members()) {
		ok = false
		r.Errorf("field declared in %s `%s`", taxa.MessageSet, ty.FullName()).Apply(
			report.Snippet(member.AST()),
			report.PageBreak,
			report.Snippet(ty.AST().Stem()),
			report.Snippetf(ty.Options().Field(builtins.MessageSet).KeyAST(), "declared as message set here"),
			report.Helpf("message set types may only declare extension ranges"),
		)
	}

	for oneof := range seq.Values(ty.Oneofs()) {
		ok = false
		r.Errorf("field declared in %s `%s`", taxa.MessageSet, ty.FullName()).Apply(
			report.Snippet(oneof.AST()),
			report.PageBreak,
			report.Snippetf(ty.Options().Field(builtins.MessageSet).KeyAST(), "declared as message set here"),
			report.Snippet(ty.AST().Stem()),
			report.Helpf("message set types may only declare extension ranges"),
		)
	}

	if ty.ExtensionRanges().Len() == 0 {
		ok = false
		r.Errorf("%s `%s` declares no %ss", taxa.MessageSet, ty.FullName(), taxa.Extensions).Apply(
			report.Snippetf(ty.Options().Field(builtins.MessageSet).KeyAST(), "declared as message set here"),
			report.Snippet(ty.AST().Stem()),
		)
	}

	if ok {
		r.Warnf("%ss are deprecated", taxa.MessageSet).Apply(
			report.Snippetf(ty.Options().Field(builtins.MessageSet).KeyAST(), "declared as message set here"),
			report.Snippet(ty.AST().Stem()),
			report.Helpf("%ss are not implemented correctly in most Protobuf implementations", taxa.MessageSet),
		)
	}
}

func validateMessageSetExtension(extn Member, r *report.Report) {
	builtins := extn.Context().builtins()
	extendee := extn.Container()
	if extn.IsRepeated() {
		_, repeated := iterx.Find(extn.AST().Type().Prefixes(), func(ty ast.TypePrefixed) bool {
			return ty.Prefix() == keyword.Repeated
		})

		r.Errorf("repeated message set extension").Apply(
			report.Snippet(repeated.PrefixToken()),
			report.PageBreak,
			report.Snippetf(extendee.Options().Field(builtins.MessageSet).KeyAST(), "declared as message set here"),
			report.Snippet(extendee.AST().Stem()),
			report.Helpf("message set extensions must be singular message fields"),
		)
	}

	if !extn.Element().IsMessage() {
		r.Errorf("non-message message set extension").Apply(
			report.Snippet(extn.AST().Type().RemovePrefixes()),
			report.PageBreak,
			report.Snippetf(extendee.Options().Field(builtins.MessageSet).KeyAST(), "declared as message set here"),
			report.Snippet(extendee.AST().Stem()),
			report.Helpf("message set extensions must be singular message fields"),
		)
	}
}

func validateExtensionDeclarations(ty Type, r *report.Report) {
	builtins := ty.Context().builtins()

	// First, walk through all of the extension ranges to get their associated
	// option objects.
	rangesByOptions := make(map[MessageValue][]ReservedRange)
	var order []MessageValue // For deterministic diagnostics.
	for r := range seq.Values(ty.ExtensionRanges()) {
		if r.Options().IsZero() {
			continue
		}
		if _, ok := rangesByOptions[r.Options()]; !ok {
			order = append(order, r.Options())
		}
		mapsx.Append(rangesByOptions, r.Options(), r)
	}

	// Declared names must be unique across all ranges of the message.
	declaredNames := make(map[string]Value)

	// Now, walk through each grouping of extensions and match up their
	// declarations.
	for _, options := range order {
		ranges := rangesByOptions[options]
		rangeSpan := func() source.Span {
			return source.JoinSeq(iterx.Map(slices.Values(ranges), func(r ReservedRange) source.Span {
				return r.AST().Span()
			}))
		}

		decls := options.Field(builtins.ExtnDecls)
		verification := options.Field(builtins.ExtnVerification)
		if v, ok := verification.AsInt(); ok && (v == 1) != decls.IsZero() {
			if decls.IsZero() {
				r.Errorf("extension range requires declarations, but does not define any").Apply(
					report.Snippetf(verification.ValueAST(), "required by this option"),
					report.Snippet(rangeSpan()),
				)
			} else {
				r.Errorf("unverified extension range defines declarations").Apply(
					report.Snippetf(decls.OptionSpan(), "defined here"),
					report.Snippetf(verification.ValueAST(), "required by this option"),
				)
			}
		}

		if decls.IsZero() {
			continue
		}

		if len(ranges) > 1 {
			// An extension range with declarations and multiple ranges
			// is not allowed.
			r.Errorf("multi-range `extensions` with extension declarations").Apply(
				report.Snippetf(decls.KeyAST(), "declaration defined here"),
				report.Snippetf(rangeSpan(), "multiple ranges declared here"),
				report.Helpf("this is rejected by protoc due to a quirk in its internal representation of extension ranges"),
			)
		}

		var haveMissingField bool
		numbers := make(map[int32]struct{})
		declaredNumbers := make(map[int64]Value)
		for elem := range seq.Values(decls.Elements()) {
			decl := elem.AsMessage()

			number := decl.Field(builtins.ExtnDeclNumber)
			if n, ok := number.AsInt(); ok {
				if prev, dup := declaredNumbers[n]; dup {
					r.Errorf("extension declaration number %d is declared multiple times", n).Apply(
						report.Snippet(number.ValueAST()),
						report.Snippetf(prev.ValueAST(), "previously declared here"),
					)
				} else {
					declaredNumbers[n] = number
				}

				// Find the range that contains n.
				var found bool
				for _, r := range ranges {
					start, end := r.Range()
					if int64(start) <= n && n <= int64(end) {
						found = true
						numbers[int32(n)] = struct{}{}
						break
					}
				}

				if !found {
					r.Errorf("out-of-range `%s` in extension declaration", number.Field().Name()).Apply(
						report.Snippet(number.ValueAST()),
						report.Snippetf(rangeSpan(), "%v must be among one of these ranges", n),
					)
				}
			} else {
				r.Errorf("extension declaration must specify `%s`", builtins.ExtnDeclNumber.Name()).Apply(
					report.Snippet(elem.AST()),
				)
				haveMissingField = true
			}

			validatePath := func(v Value, want any) bool {
				// First, check this is a valid name in the first place.
				s, _ := v.AsString()
				name := FullName(s)
				for component := range name.Components() {
					if !asciiIdent.MatchString(component) {
						d := r.Errorf("expected %s in `%s.%s`", want,
							v.Field().Container().Name(), v.Field().Name(),
						).Apply(
							report.Snippet(v.ValueAST()),
						)
						if strings.ContainsFunc(component, unicode.IsSpace) {
							d.Apply(report.Helpf("the name may not contain whitespace"))
						}
						return false
					}
				}

				if !name.Absolute() {
					d := r.Errorf("relative name in `%s.%s`",
						v.Field().Container().Name(), v.Field().Name(),
					).Apply(
						report.Snippet(v.ValueAST()),
					)

					if lit := v.ValueAST().AsLiteral(); !lit.IsZero() {
						str := lit.AsString()
						start := lit.Span().Start
						offset := str.RawContent().Start - start
						d.Apply(report.SuggestEdits(v.ValueAST(), "add a leading `.`", report.Edit{
							Start: offset, End: offset,
							Replace: ".",
						}))
					}
				}

				return true
			}

			name := decl.Field(builtins.ExtnDeclName)
			tyName := decl.Field(builtins.ExtnDeclType)

			// Reserved declarations may omit both the name and the type.
			reserved, _ := decl.Field(builtins.ExtnDeclReserved).AsBool()
			if reserved && name.IsZero() && tyName.IsZero() {
				continue
			}

			if !name.IsZero() {
				validatePath(name, "fully-qualified name")
			} else if !haveMissingField {
				r.Errorf("extension declaration must specify `%s`", builtins.ExtnDeclName.Name()).Apply(
					report.Snippet(elem.AST()),
				)
				haveMissingField = true
			}

			if !tyName.IsZero() {
				v, _ := tyName.AsString()
				if predeclared.Lookup(v) == predeclared.Unknown {
					ok := validatePath(tyName, "predeclared type or fully-qualified name")
					if ok {
						// Check to see whether this is a legit type.
						sym := ty.Context().FindSymbol(FullName(v).ToRelative())
						if !sym.IsZero() && !sym.Kind().IsType() {
							r.Warnf("expected type, got %s `%s`", sym.noun(), sym.FullName()).Apply(
								report.Snippet(tyName.ValueAST()),
								report.PageBreak,
								report.Snippetf(sym.Definition(), "`%s` declared here", sym.FullName()),
								report.Helpf("`%s.%s` must name a (possibly unimported) type", tyName.Field().Container().Name(), tyName.Field().Name()),
							)
						}
					}
				}
			} else if !haveMissingField {
				r.Errorf("extension declaration must specify `%s`", builtins.ExtnDeclType.Name()).Apply(
					report.Snippet(elem.AST()),
				)
				haveMissingField = true
			}

			if s, ok := name.AsString(); ok && !tyName.IsZero() {
				if prev, dup := declaredNames[s]; dup {
					r.Errorf("extension name `%s` is declared multiple times", s).Apply(
						report.Snippet(name.ValueAST()),
						report.Snippetf(prev.ValueAST(), "previously declared here"),
					)
				} else {
					declaredNames[s] = name
				}
			}
		}

		// Generate warnings for each range that is missing at least one value.
	missingDecls:
		for _, rr := range ranges {
			start, end := rr.Range()

			// The complexity of this loop is only O(decls), so `1 to max` will
			// not need to loop two billion times.
			for i := start; i <= end; i++ {
				if !mapsx.Contains(numbers, i) {
					r.Warnf("missing declaration for extension number `%v`", i).Apply(
						report.Snippetf(rr.AST(), "required by this range"),
						report.Notef("this is likely a mistake, but it is not rejected by protoc"),
					)
					break missingDecls // Only diagnose the first problematic range.
				}
			}
		}
	}
}

func validateDeclaredExtension(m Member, r *report.Report) {
	builtins := m.Context().builtins()

	// First, figure out whether this is a declared extension.
	extendee := m.Container()
	var decl MessageValue
	var elem Element
	var rng ReservedRange
declSearch:
	for r := range extendee.Ranges(m.Number()) {
		rng = r.AsReserved()
		decls := rng.Options().Field(builtins.ExtnDecls)
		for v := range seq.Values(decls.Elements()) {
			msg := v.AsMessage()
			number := msg.Field(builtins.ExtnDeclNumber)
			if n, ok := number.AsInt(); ok && n == int64(m.Number()) {
				elem = v
				decl = msg
				break declSearch
			}
		}
	}
	if decl.IsZero() {
		// An extension needs a matching declaration if its range has any
		// declarations or is explicitly marked as DECLARATION.
		decls := rng.Options().Field(builtins.ExtnDecls)
		verification := rng.Options().Field(builtins.ExtnVerification)
		if v, _ := verification.AsInt(); !decls.IsZero() || (!verification.IsZero() && v == 0) {
			r.Errorf("missing extension declaration for `%s`", m.FullName()).Apply(
				report.Snippet(m.AST().Value()),
				report.PageBreak,
				report.Snippetf(rng.AST(), "requires declarations"),
				report.Helpf("an extension range must declare all of its extensions if it is marked `DECLARATION` or declares any extension; otherwise, consider splitting up the range"),
			)
		}
		return // Not a declared extension.
	}

	reserved := decl.Field(builtins.ExtnDeclReserved)
	if v, _ := reserved.AsBool(); v {
		r.Errorf("use of reserved extension number").Apply(
			report.Snippet(m.AST().Value()),
			report.PageBreak,
			report.Snippetf(elem.AST(), "extension declared here"),
			report.Snippetf(reserved.ValueAST(), "... and reserved here"),
		)
	}

	name := decl.Field(builtins.ExtnDeclName)
	if v, ok := name.AsString(); ok && m.FullName() != FullName(v).ToRelative() {
		r.Errorf("unexpected %s name", taxa.Extension).Apply(
			report.Snippetf(m.AST().Name(), "expected `%s`", v),
			report.PageBreak,
			report.Snippetf(name.ValueAST(), "expected name declared here"),
		)
	}

	tyName := decl.Field(builtins.ExtnDeclType)
	repeated := decl.Field(builtins.ExtnDeclRepeated)
	wantRepeated, _ := repeated.AsBool()

	if v, ok := tyName.AsString(); ok {
		ty := PredeclaredType(predeclared.Lookup(v))
		var sym Symbol
		if ty.IsZero() {
			sym = m.Context().FindSymbol(FullName(v).ToRelative())
			ty = sym.AsType()
		}

		if m.Element() != ty || wantRepeated != m.IsRepeated() {
			want := any(sym)
			if sym.IsZero() {
				if !ty.IsZero() {
					want = ty
				} else {
					want = fmt.Sprintf("unknown type `%s`", FullName(v).ToRelative())
				}
			}

			d := r.Error(errTypeCheck{
				want: want, got: m.Element(),
				wantRepeated: wantRepeated,
				gotRepeated:  m.IsRepeated(),

				expr:       m.TypeAST(),
				annotation: tyName.ValueAST(),
			})

			if wantRepeated {
				d.Apply(report.Snippetf(repeated.OptionSpan(), "`repeated` required here"))
			}

			if !sym.IsZero() && ty.IsZero() {
				d.Apply(report.Notef("`%s` is not a type; this indicates a bug in the extension declaration", sym.FullName()))
			}
		}
	}
}

func validatePresence(m Member, r *report.Report) {
	if m.IsEnumValue() {
		return
	}

	// Extensions cannot be required. In non-editions files this comes from the
	// `required` keyword, which is not an editions feature, so it bypasses the
	// feature-gated checks below; catch it here. (In editions, `LEGACY_REQUIRED`
	// on an extension is expressed as a feature and is caught by the
	// `case m.IsExtension()` branch below instead.)
	if m.IsExtension() && m.Presence() == presence.Required {
		d := r.Errorf("%s cannot be required", taxa.Extension)
		if _, required := iterx.Find(m.AST().Type().Prefixes(), func(ty ast.TypePrefixed) bool {
			return ty.Prefix() == keyword.Required
		}); !required.IsZero() {
			d.Apply(report.Snippet(required.PrefixToken()))
		} else {
			d.Apply(report.Snippet(m.AST()))
		}
		d.Apply(report.Helpf("extensions cannot use the `required` label"))
		return
	}

	builtins := m.Context().builtins()
	feature := m.FeatureSet().Lookup(builtins.FeaturePresence)
	if !feature.IsExplicit() {
		return
	}

	switch {
	case !m.IsSingular():
		what := "repeated"
		if m.IsMap() {
			what = "map"
		}

		r.Errorf("expected singular field, found %s field", what).Apply(
			report.Snippet(m.TypeAST()),
			report.Snippetf(
				feature.Value().KeyAST(),
				"`%s` set here", feature.Field().Name(),
			),
			report.Helpf("`%s` can only be set on singular fields", feature.Field().Name()),
		)

	case m.Presence() == presence.Shared:
		r.Errorf("expected singular field, found oneof member").Apply(
			report.Snippet(m.AST()),
			report.Snippetf(m.Oneof().AST(), "defined in this oneof"),
			report.Snippetf(
				feature.Value().KeyAST(),
				"`%s` set here", feature.Field().Name(),
			),
			report.Helpf("`%s` cannot be set on oneof members", feature.Field().Name()),
			report.Helpf("all oneof members have explicit presence"),
		)

	case m.IsExtension():
		r.Errorf("expected singular field, found extension").Apply(
			report.Snippet(m.AST()),
			report.Snippetf(
				feature.Value().KeyAST(),
				"`%s` set here", feature.Field().Name(),
			),
			report.Helpf("`%s` cannot be set on extensions", feature.Field().Name()),
			report.Helpf("all singular extensions have explicit presence"),
		)
	}

	switch v, _ := feature.Value().AsInt(); v {
	case tags.FeatureSet_FieldPresence_Explicit:
	case tags.FeatureSet_FieldPresence_Implicit:
		if m.Element().IsMessage() {
			r.Error(errTypeConstraint{
				want: taxa.MessageType,
				got:  m.Element(),
				decl: m.TypeAST(),
			}).Apply(
				report.Snippet(m.TypeAST()),
				report.Snippetf(
					feature.Value().ValueAST(),
					"implicit presence set here",
				),
				report.Helpf("all message-typed fields explicit presence"),
			)
		}
	case tags.FeatureSet_FieldPresence_LegacyRequired:
		r.Warnf("required fields are deprecated").Apply(
			report.Snippet(feature.Value().ValueAST()),
			report.Helpf(
				"do not attempt to change this to `EXPLICIT` if the field is "+
					"already in-use; doing so is a wire protocol break"),
		)
	}
}

// validateClosedEnumUse rejects fields that use a closed enum where the field
// would fall back to the enum's zero value, which a closed enum need not
// define. A "proto3" message may not reference a closed enum at all; editions
// restricts this to implicit-presence fields. An unset map value is zero, so a
// closed enum used as a map value must define zero as its first value.
func validateClosedEnumUse(m Member, r *report.Report) {
	if m.IsMap() {
		_, value := m.Element().EntryFields()
		enum := value.Element()
		if !enum.IsClosedEnum() || enum.Members().Len() == 0 {
			return
		}
		if first := enum.Members().At(0); first.Number() != 0 {
			r.Errorf("map value enum `%s` must define zero as its first value", enum.FullName()).Apply(
				report.Snippet(value.TypeAST()),
				report.Snippetf(first.AST().Value(), "first value is not zero"),
				closedEnumNote(enum),
				report.Helpf("a map entry with no value decodes as the enum's default, which must be zero"),
			)
		}
		return
	}

	enum := m.Element()
	if !enum.IsClosedEnum() {
		return
	}

	switch syn := m.Context().Syntax(); {
	case syn == syntax.Proto3:
		r.Errorf("closed enum `%s` cannot be used in a \"proto3\" message", enum.FullName()).Apply(
			report.Snippet(m.TypeAST().RemovePrefixes()),
			closedEnumNote(enum),
			report.Helpf("fields in a \"proto3\" message must use open enums, which always define a zero value"),
		)
	case hasImplicitPresence(m):
		r.Errorf("closed enum `%s` cannot be used in an implicit-presence field", enum.FullName()).Apply(
			report.Snippet(m.TypeAST().RemovePrefixes()),
			closedEnumNote(enum),
			report.Helpf("an unset implicit-presence field falls back to the enum's zero value, which a closed enum need not define"),
		)
	}
}

// hasImplicitPresence reports whether m is a singular field with implicit
// presence. Editions field-presence features are not reflected by
// [Member.Presence], so the resolved feature value is consulted directly.
func hasImplicitPresence(m Member) bool {
	if !m.IsSingular() || m.Presence() == presence.Shared || m.IsExtension() {
		return false // repeated, map, oneof member, or extension
	}
	builtins := m.Context().builtins()
	v, _ := m.FeatureSet().Lookup(builtins.FeaturePresence).Value().AsInt()
	return v == tags.FeatureSet_FieldPresence_Implicit
}

// closedEnumNote points at whatever makes an enum closed: its proto2 syntax
// keyword, or its explicit `enum_type` feature.
func closedEnumNote(enum Type) report.DiagnosticOption {
	builtins := enum.Context().builtins()
	feature := enum.FeatureSet().Lookup(builtins.FeatureEnum)
	why := feature.Value().ValueAST().Span()
	if feature.IsDefault() {
		why = enum.Context().AST().Syntax().Value().Span()
	}
	return report.Snippetf(why, "`%s` is a closed enum", enum.FullName())
}

// validatePacked validates constraints on the packed option and feature.
func validatePacked(m Member, r *report.Report) {
	builtins := m.Context().builtins()

	validate := func(span source.Span, isPacked bool) {
		switch {
		case m.IsSingular():
			r.Errorf("expected repeated field, found singular field").Apply(
				report.Snippet(m.TypeAST()),
				report.Snippetf(span, "packed encoding set here"),
				report.Helpf("packed encoding can only be set on repeated fields of integer, float, `bool`, or enum type"),
			)
		case isPacked && !m.Element().IsPackable():
			r.Error(errTypeConstraint{
				want: "packable type",
				got:  m.Element(),
				decl: m.TypeAST(),
			}).Apply(
				report.Snippetf(span, "packed encoding set here"),
				report.Helpf("packed encoding can only be set on repeated fields of integer, float, `bool`, or enum type"),
			)
		}
	}

	option := m.Options().Field(builtins.Packed)
	if !option.IsZero() {
		packed, _ := option.AsBool()
		if m.Context().Syntax().IsEdition() {
			want := "PACKED"
			if !packed {
				want = "EXPANDED"
			}
			r.Error(erredition.TooNew{
				Current: m.Context().Syntax(),
				Decl:    m.Context().AST().Syntax(),
				Removed: syntax.Edition2023,

				What:  option.Field().Name(),
				Where: option.KeyAST(),
			}).Apply(option.suggestEdit(
				builtins.FeaturePacked.Name(), want,
				"replace with `%s`", builtins.FeaturePacked.Name(),
			))
		} else if packed {
			// Don't validate [packed = false], protoc accepts that.
			validate(option.ValueAST().Span(), true)
		}
	}

	feature := m.FeatureSet().Lookup(builtins.FeaturePacked)
	if feature.IsExplicit() {
		value, _ := feature.Value().AsInt()
		isPacked := value == tags.FeatureSet_RepeatedFieldEncoding_Packed
		validate(feature.Value().KeyAST().Span(), isPacked)
	}
}

func validateLazy(m Member, r *report.Report) {
	builtins := m.Context().builtins()

	validate := func(key Member) {
		lazy := m.Options().Field(key)
		if lazy.IsZero() {
			return
		}
		set, _ := lazy.AsBool()

		if !m.Element().IsMessage() {
			r.SoftError(set, errTypeConstraint{
				want: "message type",
				got:  m.Element(),
				decl: m.TypeAST(),
			}).Apply(
				report.Snippetf(lazy.KeyAST(), "`%s` set here", lazy.Field().Name()),
				report.Helpf("`%s` can only be set on message-typed fields", lazy.Field().Name()),
			)
		}

		if m.IsGroup() {
			r.SoftErrorf(set, "expected length-prefixed field").Apply(
				report.Snippet(m.AST()),
				report.Snippetf(m.AST().KeywordToken(), "groups are not length-prefixed"),
				report.Snippetf(lazy.KeyAST(), "`%s` set here", lazy.Field().Name()),
				report.Helpf("`%s` only makes sense for length-prefixed messages", lazy.Field().Name()),
			)
		}

		group := m.FeatureSet().Lookup(builtins.FeatureGroup)
		groupValue, _ := group.Value().AsInt()
		if groupValue == tags.FeatureSet_MessageEncoding_Delimited {
			d := r.SoftErrorf(set, "expected length-prefixed field").Apply(
				report.Snippet(m.AST()),
				report.Snippetf(lazy.KeyAST(), "`%s` set here", lazy.Field().Name()),
				report.Helpf("`%s` only makes sense for length-prefixed messages", lazy.Field().Name()),
			)

			if group.IsInherited() {
				d.Apply(report.PageBreak)
			}
			d.Apply(report.Snippetf(group.Value().ValueAST(), "set to use delimited encoding here"))
		}
	}

	validate(builtins.Lazy)
	validate(builtins.UnverifiedLazy)
}

func validateJSType(m Member, r *report.Report) {
	builtins := m.Context().builtins()

	option := m.Options().Field(builtins.JSType)
	if option.IsZero() {
		return
	}
	// JS_NORMAL is the default, so it's allowed on any field.
	if v, _ := option.AsInt(); v == tags.FieldOptions_JsType_JsNormal {
		return
	}

	ty := m.Element().Predeclared()
	if !ty.IsInt() || ty.Bits() != 64 {
		r.Error(errTypeConstraint{
			want: "64-bit integer type",
			got:  m.Element(),
			decl: m.TypeAST(),
		}).Apply(
			report.Snippetf(option.KeyAST(), "`%s` set here", option.Field().Name()),
			report.Helpf("`%s` is specifically for controlling the formatting of large integer types, "+
				"which lose precision when JavaScript converts them into 64-bit IEEE 754 floats", option.Field().Name()),
		)
	}
}

func validateCType(m Member, r *report.Report) {
	builtins := m.Context().builtins()
	f := m.Context()

	ctype := m.Options().Field(builtins.CType)
	if ctype.IsZero() {
		return
	}

	ctypeValue, _ := ctype.AsInt()

	var want string
	switch ctypeValue {
	case tags.FieldOptions_CType_String:
		want = "STRING"
	case tags.FieldOptions_CType_Cord:
		want = "CORD"
	case tags.FieldOptions_CType_StringPiece:
		want = "VIEW"
	}

	is2023 := f.Syntax() == syntax.Edition2023
	switch {
	case f.Syntax() > syntax.Edition2023:
		r.Error(erredition.TooNew{
			Current:    m.Context().Syntax(),
			Decl:       m.Context().AST().Syntax(),
			Deprecated: syntax.Edition2023,
			Removed:    syntax.Edition2024,

			What:  ctype.Field().Name(),
			Where: ctype.KeyAST(),
		}).Apply(ctype.suggestEdit(
			"features.(pb.cpp).string_type", want,
			"replace with `features.(pb.cpp).string_type`",
		))

	case !m.Element().Predeclared().IsString():
		d := r.SoftError(is2023, errTypeConstraint{
			want: "`string` or `bytes`",
			got:  m.Element(),
			decl: m.TypeAST(),
		}).Apply(
			report.Snippetf(ctype.KeyAST(), "`%s` set here", ctype.Field().Name()),
		)

		if !is2023 {
			d.Apply(report.Helpf("this becomes a hard error in %s", syntax.Edition2023.Name()))
		}

	case m.IsExtension() && ctypeValue == tags.FieldOptions_CType_Cord:
		d := r.SoftErrorf(is2023, "cannot use `CORD` on an extension field").Apply(
			report.Snippet(m.AST()),
			report.Snippetf(ctype.ValueAST(), "`CORD` set here"),
		)

		if !is2023 {
			d.Apply(report.Helpf("this becomes a hard error in %s", syntax.Edition2023.Name()))
		}

	case is2023:
		r.Warn(erredition.TooNew{
			Current:    m.Context().Syntax(),
			Decl:       m.Context().AST().Syntax(),
			Deprecated: syntax.Edition2023,
			Removed:    syntax.Edition2024,

			What:  ctype.Field().Name(),
			Where: ctype.KeyAST(),
		}).Apply(ctype.suggestEdit(
			"features.(pb.cpp).string_type", want,
			"replace with `features.(pb.cpp).string_type`",
		))
	}
}

func validateUTF8(m Member, r *report.Report) {
	builtins := m.Context().builtins()

	feature := m.FeatureSet().Lookup(builtins.FeatureUTF8)
	if !feature.IsExplicit() {
		return
	}

	if m.Element().Predeclared() == predeclared.String {
		return
	}
	if k, v := m.Element().EntryFields(); k.Element().Predeclared() == predeclared.String ||
		v.Element().Predeclared() == predeclared.String {
		return
	}
	r.Error(errTypeConstraint{
		want: "`string`",
		got:  m.Element(),
		decl: m.TypeAST(),
	}).Apply(
		report.Snippetf(
			feature.Value().KeyAST(),
			"`%s` set here", feature.Field().Name(),
		),
		report.Helpf(
			"`%s` can only be set on `string` typed fields, "+
				"or map fields whose key or value is `string`",
			feature.Field().Name(),
		),
	)
}

func validateMessageEncoding(m Member, r *report.Report) {
	builtins := m.Context().builtins()
	feature := m.FeatureSet().Lookup(builtins.FeatureGroup)
	if !feature.IsExplicit() {
		return
	}

	if m.Element().IsMessage() && !m.IsMap() {
		return
	}

	d := r.Error(errTypeConstraint{
		want: taxa.MessageType,
		got:  m.Element(),
		decl: m.TypeAST(),
	}).Apply(
		report.Snippetf(
			feature.Value().KeyAST(),
			"`%s` set here", feature.Field().Name(),
		),
		report.Helpf(
			"`%s` can only be set on message-typed fields", feature.Field().Name(),
		),
	)

	if m.IsMap() {
		d.Apply(report.Helpf(
			"even though map fields count as repeated message-typed fields, "+
				"`%s` cannot be set on them",
			feature.Field().Name(),
		))
	}
}

func validateDefault(m Member, r *report.Report) {
	option := m.PseudoOptions().Default
	if option.IsZero() {
		return
	}

	if file := m.Context(); file.Syntax() == syntax.Proto3 {
		r.Errorf("custom default in \"proto3\"").Apply(
			report.Snippet(option.OptionSpan()),
			report.PageBreak,
			report.Snippetf(file.AST().Syntax().Value(), "\"proto3\" specified here"),
			report.Helpf("custom defaults cannot be defined in \"proto3\" only"),
		)
	}

	if m.IsRepeated() || m.Element().IsMessage() {
		r.Error(errTypeConstraint{
			want: "singular scalar- or enum-typed field",
			got:  m.Element(),
			decl: m.TypeAST(),
		}).Apply(
			report.Snippetf(option.KeyAST(), "custom default specified here"),
			report.Helpf("custom defaults are only for non-repeated fields that have a non-message type"),
		)
	}

	if m.IsUnicode() {
		if s, _ := option.AsString(); !utf8.ValidString(s) {
			r.Warn(&errNotUTF8{value: option.Elements().At(0)}).Apply(
				report.Helpf("protoc erroneously accepts non-UTF-8 defaults for UTF-8 fields; for all other options, UTF-8 validation failure causes protoc to crash"),
			)
		}
	}

	// Warn if the zero value is used, because it's redundant.
	if option.IsZeroValue() {
		r.Warnf("redundant custom default").Apply(
			report.Snippetf(option.ValueAST(), "this is the zero value for `%s`", m.Element().FullName()),
			report.Helpf("fields without a custom default will default to the zero value, making this option redundant"),
		)
	}
}

// validateUTF8Values validates that strings in a value are actually UTF-8.
func validateUTF8Values(v Value, r *report.Report) {
	for elem := range seq.Values(v.Elements()) {
		if v.Field().IsUnicode() {
			if s, _ := elem.AsString(); !utf8.ValidString(s) {
				r.Error(&errNotUTF8{value: elem})
			}
		}
	}
}

// looksLikeGroup reports whether m can be referenced by type name in a message
// literal, ignoring delimitation.
//
// See protoc's IsGroupLike.
func looksLikeGroup(m Member) bool {
	ty := m.Element()
	return m.IsMessageField() && ty.IsMessage() &&
		ty.Context() == m.Context() &&
		ty.FullName().Parent() == m.FullName().Parent() &&
		strings.ToLower(ty.Name()) == m.Name()
}

// validateGroupKeys checks that fields referenced by their type name in a
// message literal are delimited.
func validateGroupKeys(v Value, r *report.Report) {
	field := v.Field()
	// A type named the same as its field is a duplicate symbol, reported
	// elsewhere; there is no distinct type name to reject here.
	if !looksLikeGroup(field) || field.IsGroup() || field.Element().Name() == field.Name() {
		return
	}
	encoding, _ := field.FeatureSet().Lookup(field.Context().builtins().FeatureGroup).Value().AsInt()
	if encoding == tags.FeatureSet_MessageEncoding_Delimited {
		return
	}

	for key := range seq.Values(v.KeyASTs()) {
		if key.Kind() != ast.ExprKindPath || key.AsPath().Canonicalized() != field.Element().Name() {
			continue
		}
		r.Errorf("%s `%s` referenced incorrectly", field.noun(), field.FullName()).Apply(
			report.Snippetf(key, "referenced here"),
			report.SuggestEdits(key, fmt.Sprintf("reference it as `%s`", field.Name()), report.Edit{
				Start: 0, End: key.Span().Len(),
				Replace: field.Name(),
			}),
			report.Notef("only delimited fields may be referenced by their type name"),
		)
	}
}

func validateVisibility(ty Type, r *report.Report) {
	key := ty.Context().builtins().FeatureVisibility
	if key.IsZero() {
		return
	}
	feature := ty.FeatureSet().Lookup(key)
	value, _ := feature.Value().AsInt()
	strict := value == tags.FeatureSet_DefaultSymbolVisibility_Strict
	var impliedExport bool
	switch value {
	case tags.FeatureSet_DefaultSymbolVisibility_Unknown,
		tags.FeatureSet_DefaultSymbolVisibility_ExportAll:
		impliedExport = true
	case tags.FeatureSet_DefaultSymbolVisibility_ExportTopLevel:
		impliedExport = ty.Parent().IsZero()
	case tags.FeatureSet_DefaultSymbolVisibility_LocalAll,
		tags.FeatureSet_DefaultSymbolVisibility_Strict:
		impliedExport = false
	}

	var why source.Span
	if feature.IsDefault() {
		why = ty.Context().AST().Syntax().Value().Span()
	} else {
		why = feature.Value().ValueAST().Span()
	}

	vis := id.Wrap(ty.AST().Context().Stream(), ty.Raw().visibility)
	export := vis.Keyword() == keyword.Export
	if !ty.Raw().visibility.IsZero() && export == impliedExport {
		r.Warnf("redundant visibility modifier").Apply(
			report.Snippetf(vis, "specified here"),
			report.PageBreak,
			report.Snippetf(why, "this implies it"),
		)
	}

	if !strict || !export { // STRICT
		return
	}

	// STRICT requires that we check two things:
	//
	// 1. Nested types are not explicitly exported.
	// 2. Unless they are enums nested within a top-level, local message that
	//    reserves all of its field numbers.
	parent := ty.Parent()
	if ty.Parent().IsZero() {
		return
	}

	if ty.IsMessage() {
		r.Errorf("nested message type marked as exported").Apply(
			report.Snippetf(vis, "nested type exported here"),
			report.Snippetf(parent.AST(), "... within this type"),
			report.PageBreak,
			report.Snippetf(why, "`STRICT` specified here"),
			report.Helpf("in strict mode, nested message types cannot be marked as "+
				"exported, even if all the field numbers of its parent are reserved"),
		)
		return
	}

	if !parent.Parent().IsZero() || !isLocal(parent) {
		r.Errorf("nested enum type marked as exported").Apply(
			report.Snippetf(vis, "nested type exported here"),
			report.Snippetf(parent.AST(), "... within this type"),
			report.PageBreak,
			report.Snippetf(why, "`STRICT` specified here"),
			report.Helpf("in strict mode, a nested enum type can only be marked as exported "+
				"if it is nested within a top-level `local` message that declares `reserved 1 to max;`"),
		)
		return
	}

	start, end := parent.AbsoluteRange()

	// Find any gaps in the reserved ranges.
	gap := start
	ranges := slices.Collect(seq.Values(parent.ReservedRanges()))
	if len(ranges) > 0 {
		slices.SortFunc(ranges, cmpx.Join(
			cmpx.Key(func(r ReservedRange) int32 {
				start, _ := r.Range()
				return start
			}),
			cmpx.Key(func(r ReservedRange) int32 {
				start, end := r.Range()
				return end - start
			}),
		))

		// Skip all ranges whose end is less than start.
		for len(ranges) > 0 {
			_, end := ranges[0].Range()
			if end >= start {
				break
			}
			ranges = ranges[1:]
		}

		for _, rr := range ranges {
			a, b := rr.Range()
			if gap < a {
				// We're done, gap is not reserved.
				break
			}
			gap = b + 1
		}
	}

	if end <= gap && parent.ReservedRanges().Len() == 1 {
		return
	}

	if end <= gap {
		// protoc requires the literal `reserved 1 to max;`, even if multiple
		// ranges reserve the same numbers.
		ranges := parent.ReservedRanges()
		//nolint:dupword
		r.Errorf("expected exactly one reserved range").Apply(
			report.Snippetf(vis, "nested type exported here"),
			report.Snippetf(parent.AST(), "... within this type"),
			report.Snippetf(ranges.At(0).AST(), "one here"),
			report.Snippetf(ranges.At(1).AST(), "another here"),
			report.PageBreak,
			report.Snippetf(why, "`STRICT` specified here"),
			report.Helpf("in strict mode, nesting an exported type within another type "+
				"requires that that type declare `reserved 1 to max;`, even if all of its field "+
				"numbers are `reserved`"),
			report.Helpf("replace these ranges with a single `reserved 1 to max;`"),
		)
		return
	}

	//nolint:dupword
	r.Errorf("%s `%s` does not reserve all field numbers", parent.noun(), parent.FullName()).Apply(
		report.Snippetf(vis, "nested type exported here"),
		report.Snippetf(parent.AST(), "... within this type"),
		report.PageBreak,
		report.Snippetf(why, "`STRICT` specified here"),
		report.Helpf("in strict mode, nesting an exported type within another type "+
			`requires that that type reserve every field number (the "C++ namespace exception"), `+
			"but this type does not reserve the field number %d", gap),
	)
}

// Limits enforced by PROTO_LIMITS2026.
const (
	limit2026FieldsPerMessage = 1500
	limit2026OneofsPerMessage = 1000
	limit2026FieldsPerOneof   = 1200
	limit2026ValuesPerEnum    = 1700
)

// validateProtoLimits validates the limits set by features.enforce_proto_limits.
func validateProtoLimits(ty Type, r *report.Report) {
	key := ty.Context().builtins().FeatureProtoLimits
	if key.IsZero() {
		return // Feature doesn't exist (pre-2026)
	}
	if ty.Context().Syntax() < syntax.Edition2026 {
		return // Limits are only enforced by default in 2026 and later
	}

	enforced := func(featureSet FeatureSet) bool {
		value, _ := featureSet.Lookup(key).Value().AsInt()
		return value != tags.FeatureSet_ProtoLimitsFeature_EnforceProtoLimits_LegacyNoExplicitLimits
	}
	check := func(what string, span source.Spanner, count, limit int) {
		if count <= limit {
			return
		}
		r.Errorf("%s exceeds the limit of %d", what, limit).Apply(
			report.Snippetf(span, "this has %d", count),
			report.Helpf("set `features.enforce_proto_limits = LEGACY_NO_EXPLICIT_LIMITS` to opt out of this check"),
		)
	}

	switch {
	case !enforced(ty.FeatureSet()):
	case ty.IsEnum():
		check("number of enum values", ty.AST().Name(), ty.Members().Len(), limit2026ValuesPerEnum)
	default:
		check("number of fields", ty.AST().Name(), ty.Members().Len(), limit2026FieldsPerMessage)
		check("number of oneofs", ty.AST().Name(), ty.Oneofs().Len(), limit2026OneofsPerMessage)
	}

	for oneof := range seq.Values(ty.Oneofs()) {
		if enforced(oneof.FeatureSet()) {
			check("number of fields in oneof", oneof.AST().Name(), oneof.Members().Len(), limit2026FieldsPerOneof)
		}
	}
}

// isLocal returns whether a top-level type is local, either explicitly or
// because the file's default_symbol_visibility makes it so. This matches the
// check protoc uses for the STRICT nested enum exception.
func isLocal(ty Type) bool {
	switch id.Wrap(ty.AST().Context().Stream(), ty.Raw().visibility).Keyword() {
	case keyword.Local:
		return true
	case keyword.Export:
		return false
	}

	key := ty.Context().builtins().FeatureVisibility
	value, _ := ty.Context().FeatureSet().Lookup(key).Value().AsInt()
	return value == tags.FeatureSet_DefaultSymbolVisibility_Strict ||
		value == tags.FeatureSet_DefaultSymbolVisibility_LocalAll
}

func validateNamingStyle(f *File, r *report.Report) {
	key := f.builtins().FeatureNamingStyle
	if key.IsZero() {
		return // Feature doesn't exist (pre-2024)
	}
	if !f.Syntax().IsEdition() {
		return // Features cannot be set outside of editions
	}

	// Like protoc, each style implies all earlier ones, and STYLE_LEGACY
	// disables them all.
	styleOf := func(featureSet FeatureSet) int64 {
		value, _ := featureSet.Lookup(key).Value().AsInt()
		return value
	}
	atLeast := func(value, style int64) bool {
		return value >= style && value != tags.FeatureSet_EnforceNamingStyle_Legacy
	}
	isStyle2024 := func(featureSet FeatureSet) bool {
		return atLeast(styleOf(featureSet), tags.FeatureSet_EnforceNamingStyle_2024)
	}

	// Validate package name (file-level scope).
	if isStyle2024(f.FeatureSet()) {
		pkg := f.Package()
		if pkg != "" && !isValidPackageName(string(pkg)) {
			r.Errorf("package name should be lower_snake_case").Apply(
				report.Snippetf(f.AST().Package().Path(), "this name violates STYLE2024"),
				report.Helpf("STYLE2024 requires package names to be lower_snake_case or dot.delimited.lower_snake_case"),
			)
		}
	}

	// Validate all services in the file.
	for svc := range seq.Values(f.Services()) {
		name := svc.Name()
		// PascalCase required for services.
		if isStyle2024(svc.FeatureSet()) && !isPascalCase(name) {
			r.Errorf("service name should be PascalCase").Apply(
				report.Snippetf(svc.AST().Name(), "this name violates STYLE2024"),
				report.Helpf("STYLE2024 requires service names to be PascalCase (e.g., MyService)"),
			)
		}

		// Validate RPC method names.
		for method := range seq.Values(svc.Methods()) {
			if method.IsZero() || !isStyle2024(method.FeatureSet()) {
				continue
			}
			methodName := method.Name()
			if !isPascalCase(methodName) {
				r.Errorf("RPC method name should be PascalCase").Apply(
					report.Snippetf(method.AST().Name(), "this name violates STYLE2024"),
					report.Helpf("STYLE2024 requires RPC method names to be PascalCase (e.g., GetMessage)"),
				)
			}
		}
	}

	// Validate naming conventions based on type.
	for ty := range seq.Values(f.AllTypes()) {
		name := ty.Name()
		switch {
		case ty.IsMessage():
			// PascalCase required for messages.
			if isStyle2024(ty.FeatureSet()) && !isPascalCase(name) {
				r.Errorf("%s name should be PascalCase", ty.noun()).Apply(
					report.Snippetf(ty.AST().Name(), "this name violates STYLE2024"),
					report.Helpf("STYLE2024 requires message names to be PascalCase (e.g., MyMessage)"),
				)
			}

			// Validate field names (check at field level).
			for field := range seq.Values(ty.Members()) {
				style := styleOf(field.FeatureSet())
				if !atLeast(style, tags.FeatureSet_EnforceNamingStyle_2024) {
					continue
				}
				if !field.IsGroup() && !isSnakeCase(field.Name()) {
					r.Errorf("field name should be snake_case").Apply(
						report.Snippetf(field.AST().Name(), "this name violates STYLE2024"),
						report.Helpf("STYLE2024 requires field names to be snake_case (e.g., my_field)"),
					)
				}
				if atLeast(style, tags.FeatureSet_EnforceNamingStyle_2026) {
					validateNameCollision(ty, "field", field.Name(), field.AST().Name(), r)
				}
			}

			// Validate oneof names (check at oneof level).
			for oneof := range seq.Values(ty.Oneofs()) {
				style := styleOf(oneof.FeatureSet())
				if !atLeast(style, tags.FeatureSet_EnforceNamingStyle_2024) {
					continue
				}
				if !isSnakeCase(oneof.Name()) {
					r.Errorf("oneof name should be snake_case").Apply(
						report.Snippetf(oneof.AST().Name(), "this name violates STYLE2024"),
						report.Helpf("STYLE2024 requires oneof names to be snake_case (e.g., my_choice)"),
					)
				}
				if atLeast(style, tags.FeatureSet_EnforceNamingStyle_2026) {
					validateNameCollision(ty, "oneof", oneof.Name(), oneof.AST().Name(), r)
				}
			}
		case ty.IsEnum():
			// PascalCase required for enums.
			if isStyle2024(ty.FeatureSet()) && !isPascalCase(name) {
				r.Errorf("%s name should be PascalCase", ty.noun()).Apply(
					report.Snippetf(ty.AST().Name(), "this name violates STYLE2024"),
					report.Helpf("STYLE2024 requires enum names to be PascalCase (e.g., MyEnum)"),
				)
			}

			// Validate enum value names (check at value level).
			for value := range seq.Values(ty.Members()) {
				if value.IsZero() || !isStyle2024(value.FeatureSet()) {
					continue
				}
				valueName := value.Name()
				if !isScreamingSnakeCase(valueName) {
					r.Errorf("enum value name should be SCREAMING_SNAKE_CASE").Apply(
						report.Snippetf(value.AST().Name(), "this name violates STYLE2024"),
						report.Helpf("STYLE2024 requires enum value names to be SCREAMING_SNAKE_CASE (e.g., MY_VALUE)"),
					)
				}
			}
		}
	}

	for extn := range seq.Values(f.AllExtensions()) {
		style := styleOf(extn.FeatureSet())
		if !atLeast(style, tags.FeatureSet_EnforceNamingStyle_2024) {
			continue
		}
		if !extn.IsGroup() && !isSnakeCase(extn.Name()) {
			r.Errorf("extension name should be snake_case").Apply(
				report.Snippetf(extn.AST().Name(), "this name violates STYLE2024"),
				report.Helpf("STYLE2024 requires extension names to be snake_case (e.g., my_extension)"),
			)
		}
		if atLeast(style, tags.FeatureSet_EnforceNamingStyle_2026) {
			// Like protoc, an extension is checked against the fields and
			// oneofs of its extendee, but not against other extensions.
			validateNameCollision(extn.Container(), "extension", extn.Name(), extn.AST().Name(), r)
		}
	}
}

var (
	// collisionOptOut tells the user how to disable the STYLE2026 collision
	// checks.
	collisionOptOut = report.Helpf("set `features.enforce_naming_style = STYLE2024` to opt out of this check")

	// collisionPrefixes are the prefixes checked by STYLE2026.
	collisionPrefixes = []string{"has_", "get_", "set_", "clear_"}
)

// validateNameCollision checks the STYLE2026 rules for a field, oneof or
// extension name that is likely to collide in generated code with the fields
// and oneofs of ty.
func validateNameCollision(ty Type, noun, name string, span source.Spanner, r *report.Report) {
	if name == "descriptor" {
		r.Errorf("%s cannot be named `descriptor`", noun).Apply(
			report.Snippetf(span, "this name violates STYLE2026"),
			report.Helpf("this name can collide with generated code"),
			collisionOptOut,
		)
		return
	}

	for _, prefix := range collisionPrefixes {
		other, ok := strings.CutPrefix(name, prefix)
		if !ok {
			continue
		}
		if prev := fieldOrOneofByName(ty, other); prev != nil {
			r.Errorf("%s name cannot begin with `%s` if `%s` exists", noun, prefix, other).Apply(
				report.Snippetf(span, "this name violates STYLE2026"),
				report.Snippetf(prev, "`%s` declared here", other),
				report.Helpf("this name can collide with generated code for `%s`", other),
				collisionOptOut,
			)
			return
		}
	}

	if other, ok := strings.CutSuffix(name, "_value"); ok {
		if prev := fieldOrOneofByName(ty, other); prev != nil {
			r.Errorf("%s name cannot end with `_value` if `%s` exists", noun, other).Apply(
				report.Snippetf(span, "this name violates STYLE2026"),
				report.Snippetf(prev, "`%s` declared here", other),
				report.Helpf("this name can collide with generated code for `%s`", other),
				collisionOptOut,
			)
		}
	}
}

// fieldOrOneofByName returns the name of the field or oneof of ty called
// name, or nil if there is none. Fields and oneofs share a namespace for the
// STYLE2026 collision checks.
func fieldOrOneofByName(ty Type, name string) source.Spanner {
	if field := ty.MemberByName(name); !field.IsZero() {
		return field.AST().Name()
	}
	for oneof := range seq.Values(ty.Oneofs()) {
		if oneof.Name() == name {
			return oneof.AST().Name()
		}
	}
	return nil
}

// isPascalCase checks if a name is in PascalCase format.
func isPascalCase(name string) bool {
	if len(name) == 0 {
		return false
	}
	// Must start with uppercase letter.
	if !unicode.IsUpper(rune(name[0])) {
		return false
	}
	// Should not contain underscores.
	if strings.Contains(name, "_") {
		return false
	}
	// All characters should be letters or digits.
	for _, r := range name {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			return false
		}
	}
	return true
}

// isSnakeCase checks if a name is in snake_case format.
func isSnakeCase(name string) bool {
	if len(name) == 0 {
		return false
	}
	// Must start with lowercase letter.
	if !unicode.IsLower(rune(name[0])) {
		return false
	}
	// Should not have leading underscore.
	if strings.HasPrefix(name, "_") {
		return false
	}
	// Should only contain lowercase letters, digits, and underscores.
	for i, r := range name {
		if !unicode.IsLower(r) && !unicode.IsDigit(r) && r != '_' {
			return false
		}
		// Underscore must be followed by a letter (not a digit or another underscore).
		if r == '_' && i+1 < len(name) {
			next := rune(name[i+1])
			if !unicode.IsLower(next) {
				return false
			}
		}
	}
	// Should not have consecutive underscores or end with underscore.
	if strings.Contains(name, "__") || strings.HasSuffix(name, "_") {
		return false
	}
	return true
}

// isScreamingSnakeCase checks if a name is in SCREAMING_SNAKE_CASE format.
func isScreamingSnakeCase(name string) bool {
	if len(name) == 0 {
		return false
	}
	// Should only contain uppercase letters, digits, and underscores.
	for i, r := range name {
		if !unicode.IsUpper(r) && !unicode.IsDigit(r) && r != '_' {
			return false
		}
		// Underscore must be followed by a letter (not a digit or another underscore).
		if r == '_' && i+1 < len(name) {
			next := rune(name[i+1])
			if !unicode.IsUpper(next) {
				return false
			}
		}
	}
	// Should not have consecutive underscores or start/end with underscore.
	if strings.Contains(name, "__") || strings.HasPrefix(name, "_") || strings.HasSuffix(name, "_") {
		return false
	}
	return true
}

// isValidPackageName checks if a package name is in lower_snake_case or dot.delimited.lower_snake_case format.
func isValidPackageName(name string) bool {
	if len(name) == 0 {
		return false
	}
	// Split on dots and validate each component.
	for part := range strings.SplitSeq(name, ".") {
		if len(part) == 0 {
			return false
		}
		// Each part should be lower_snake_case.
		if !isSnakeCase(part) {
			return false
		}
	}
	return true
}

// errNotUTF8 diagnoses a non-UTF8 value.
type errNotUTF8 struct {
	value Element
}

func (e *errNotUTF8) Diagnose(d *report.Diagnostic) {
	d.Apply(report.Message("non-UTF-8 string literal"))

	if lit := e.value.AST().AsLiteral().AsString(); !lit.IsZero() {
		// Figure out the byte offset and the invalid byte. Because this will
		// necessarily have come from a \xNN escape, we should look for it.
		text := lit.Text()
		offset := 0
		var invalid byte
		for text != "" {
			r, n := utf8.DecodeRuneInString(text[offset:])
			if r == utf8.RuneError {
				invalid = text[offset]
				break
			}

			offset += n
		}

		// Now, find the invalid escape...
		var esc token.Escape
		for escape := range seq.Values(lit.Escapes()) {
			if escape.Byte == invalid {
				esc = escape
				break
			}
		}

		d.Apply(report.Snippetf(esc.Span, "non-UTF-8 byte"))
	} else {
		// String came from non-literal.
		d.Apply(report.Snippet(e.value.AST()))
	}

	d.Apply(
		report.Snippetf(e.value.Field().AST(), "this field requires a UTF-8 string"),
	)

	// Figure out where the relevant feature was set.
	builtins := e.value.Context().builtins()
	feature := e.value.Field().FeatureSet().Lookup(builtins.FeatureUTF8)
	if !feature.IsDefault() {
		if feature.IsInherited() {
			d.Apply(report.PageBreak)
		}
		d.Apply(report.Snippetf(feature.Value().ValueAST(), "UTF-8 required here"))
	} else {
		d.Apply(
			report.PageBreak,
			report.Snippetf(e.value.Context().AST().Syntax().Value(), "UTF-8 required here"),
		)
	}
}
