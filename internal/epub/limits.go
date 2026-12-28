package epub

import "runtime/debug"

// maxMarkupBytes is the most that the chapters, drawings, stylesheets and
// lists of a book may have together.
const maxMarkupBytes = 128 << 20

// memory returns a part of the memory that this program was told to get along
// with (GOMEMLIMIT, as in fly.toml), but at most the given number. A server
// that takes more than it has is killed.
func memory(part, most int64) int64 { return min(most, debug.SetMemoryLimit(-1)/part) }

// MaxMarkup is how much text and drawings a book can have.
func MaxMarkup() int64 { return memory(6, maxMarkupBytes) }
