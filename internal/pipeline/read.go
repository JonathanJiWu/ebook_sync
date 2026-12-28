package pipeline

import (
	"bytes"
	"io"
	"os"

	"github.com/JonathanJiWu/ebook_sync/internal/model"
)

// MaxSourceBytes is the largest file accepted (schema limit).
const MaxSourceBytes = 300 << 20

var errTooLarge = model.Rejectf("FMT-004", model.RejectTooLarge, "The file is larger than %d MB.", MaxSourceBytes>>20)

// ReadFile reads a book file. One that is too large is refused by its size,
// without reading it.
func ReadFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if fi.Size() > MaxSourceBytes {
		return nil, errTooLarge
	}
	return Read(f, fi.Size())
}

// Read reads a book of about size bytes (-1: not known), and refuses one
// that is too large.
func Read(r io.Reader, size int64) ([]byte, error) { return read(r, size, MaxSourceBytes) }

func read(r io.Reader, size, limit int64) ([]byte, error) {
	var b bytes.Buffer
	b.Grow(int(min(max(size, 0), limit)) + bytes.MinRead)
	if _, err := b.ReadFrom(io.LimitReader(r, limit+1)); err != nil {
		return nil, err
	}
	if int64(b.Len()) > limit {
		return nil, errTooLarge
	}
	return b.Bytes(), nil
}
