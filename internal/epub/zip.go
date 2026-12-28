// Package epub reads, sanitizes, normalizes and rebuilds EPUB files, and
// converts them to KEPUB with kepubify.
package epub

import (
	"archive/zip"
	"bytes"
	"io"
	"path"
	"strings"
	"unicode/utf8"

	"github.com/JonathanJiWu/ebook_sync/internal/model"
)

// Limits are the safety-gate limits applied to every archive (plan section 4.3).
type Limits struct {
	MaxEntries           int
	MaxTotalUncompressed int64
	MaxRatio             float64 // of one file of at least RatioMinSize
	RatioMinSize         int64
	MaxTotalRatio        float64 // of the whole archive, if it expands to TotalRatioMinSize
	TotalRatioMinSize    int64
	MaxNameBytes         int
}

// DefaultLimits are the production limits.
var DefaultLimits = Limits{
	MaxEntries:           10000,
	MaxTotalUncompressed: 1 << 30,
	MaxRatio:             100,
	RatioMinSize:         1 << 20,
	MaxTotalRatio:        20,
	TotalRatioMinSize:    64 << 20,
	MaxNameBytes:         255,
}

// Files is the content of an archive: path -> bytes, plus the original order.
type Files struct {
	Data  map[string][]byte
	Order []string
	lower map[string]string // lower-case name -> name, once Lookup needs it
}

// Get returns a file's bytes (nil if absent).
func (f *Files) Get(name string) []byte { return f.Data[name] }

// Has reports whether name exists.
func (f *Files) Has(name string) bool { _, ok := f.Data[name]; return ok }

// Put adds or replaces a file.
func (f *Files) Put(name string, data []byte) {
	if _, ok := f.Data[name]; !ok {
		f.Order = append(f.Order, name)
		if f.lower != nil {
			f.lower[strings.ToLower(name)] = name
		}
	}
	f.Data[name] = data
}

// Delete removes a file.
func (f *Files) Delete(name string) {
	if _, ok := f.Data[name]; !ok {
		return
	}
	delete(f.Data, name)
	if l := strings.ToLower(name); f.lower[l] == name {
		delete(f.lower, l)
	}
	for i, n := range f.Order {
		if n == name {
			f.Order = append(f.Order[:i], f.Order[i+1:]...)
			break
		}
	}
}

// Lookup finds a file by exact name, falling back to a case-insensitive match.
func (f *Files) Lookup(name string) (string, bool) {
	if _, ok := f.Data[name]; ok {
		return name, true
	}
	if f.lower == nil {
		f.lower = map[string]string{}
		for _, n := range f.Order {
			f.lower[strings.ToLower(n)] = n
		}
	}
	n, ok := f.lower[strings.ToLower(name)]
	return n, ok
}

// Taken reports whether a new file cannot have this name: an archive with two
// names that differ only by letter case is refused.
func (f *Files) Taken(name string) bool { _, ok := f.Lookup(name); return ok }

// TotalSize is the sum of all file sizes.
func (f *Files) TotalSize() int64 {
	var n int64
	for _, d := range f.Data {
		n += int64(len(d))
	}
	return n
}

// ReadZip applies the safety gate to a ZIP archive and reads every entry into
// memory. Declared sizes are checked before decompression; archive/zip enforces
// that entries do not inflate beyond their declared size.
func ReadZip(data []byte, lim Limits) (*Files, error) {
	return readZip(data, lim, func(string) bool { return true })
}

// readZip is ReadZip, but it only keeps the content of the files that want
// asks for. The others are read as well, to see that they are whole.
func readZip(data []byte, lim Limits, want func(name string) bool) (*Files, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, model.Rejectf("ZIP-001", model.RejectDamaged, "This file is damaged: it cannot be opened as an EPUB (%v). If you downloaded it, download it again.", err)
	}
	if len(zr.File) > lim.MaxEntries {
		return nil, model.Rejectf("ZIP-002", model.RejectUnsafe, "This book has %d files inside; the limit is %d.", len(zr.File), lim.MaxEntries)
	}
	var total uint64
	seen := map[string]string{}
	for _, f := range zr.File {
		name := f.Name
		if strings.HasSuffix(name, "/") {
			continue
		}
		if err := checkName(name, lim); err != nil {
			return nil, err
		}
		lower := strings.ToLower(name)
		if prev, ok := seen[lower]; ok {
			return nil, model.Rejectf("ZIP-004", model.RejectUnsafe, "This book contains two files whose names differ only by letter case (%q and %q).", prev, name)
		}
		seen[lower] = name
		if f.Flags&0x1 != 0 {
			return nil, model.Rejectf("ZIP-005", model.RejectUnsafe, "This book contains an encrypted ZIP entry (%s).", name)
		}
		if f.Mode()&0o170000 == 0o120000 { // symlink
			return nil, model.Rejectf("ZIP-006", model.RejectUnsafe, "This book contains a symbolic link (%s).", name)
		}
		if f.Method != zip.Store && f.Method != zip.Deflate {
			return nil, model.Rejectf("ZIP-007", model.RejectDamaged, "This book uses an unsupported ZIP compression method for %s.", name)
		}
		if total += f.UncompressedSize64; max(total, f.UncompressedSize64) > uint64(lim.MaxTotalUncompressed) { // the sum can wrap around
			return nil, model.Rejectf("ZIP-003", model.RejectUnsafe, "This book expands to more than %d MB; the limit protects your laptop and Kobo.", lim.MaxTotalUncompressed>>20)
		}
		if int64(f.UncompressedSize64) > lim.RatioMinSize {
			comp := f.CompressedSize64
			if comp == 0 {
				comp = 1
			}
			if float64(f.UncompressedSize64)/float64(comp) > lim.MaxRatio {
				return nil, model.Rejectf("ZIP-008", model.RejectUnsafe, "This file looks like a zip bomb (%s compresses more than %.0f:1).", name, lim.MaxRatio)
			}
		}
	}
	if total > uint64(lim.TotalRatioMinSize) && float64(total) > lim.MaxTotalRatio*float64(len(data)) {
		return nil, model.Rejectf("ZIP-008", model.RejectUnsafe, "This file looks like a zip bomb (it expands to more than %.0f times its size).", lim.MaxTotalRatio)
	}
	files := &Files{Data: map[string][]byte{}}
	for _, f := range zr.File {
		if strings.HasSuffix(f.Name, "/") {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return nil, model.Rejectf("ZIP-009", model.RejectDamaged, "This book is damaged: %s cannot be read (%v).", f.Name, err)
		}
		var content []byte
		if want(f.Name) {
			content = make([]byte, f.UncompressedSize64)
			_, err = io.ReadFull(rc, content)
		}
		if err == nil {
			// The checksum and the size are checked at the end of a file.
			_, err = io.Copy(io.Discard, rc)
		}
		rc.Close()
		if err != nil {
			return nil, model.Rejectf("ZIP-009", model.RejectDamaged, "This book is damaged: %s cannot be read (%v).", f.Name, err)
		}
		files.Put(f.Name, content)
	}
	return files, nil
}

func checkName(name string, lim Limits) error {
	bad := func(why string) error {
		return model.Rejectf("ZIP-010", model.RejectUnsafe, "This book contains an unsafe file name (%q: %s).", name, why)
	}
	switch {
	case len(name) == 0:
		return bad("empty")
	case len(name) > lim.MaxNameBytes:
		return bad("too long")
	case !utf8.ValidString(name):
		return bad("not valid UTF-8")
	case strings.ContainsRune(name, 0):
		return bad("contains NUL")
	case strings.Contains(name, `\`):
		return bad("contains a backslash")
	case strings.HasPrefix(name, "/"):
		return bad("absolute path")
	case len(name) >= 2 && name[1] == ':':
		return bad("drive letter")
	}
	for _, part := range strings.Split(name, "/") {
		if part == ".." || part == "." {
			return bad("path traversal")
		}
	}
	if path.Clean(name) != name {
		return bad("not a clean path")
	}
	return nil
}
