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

import "github.com/bufbuild/protocompile/experimental/source/length"

// LocationEscaped is like [File.Location], but measures a non-printable
// character as its escape, which is what the report renderer does.
func (f *File) LocationEscaped(offset int, units length.Unit) Location {
	return location(f, offset, units, false)
}
