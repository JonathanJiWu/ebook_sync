package pipeline

import (
	"io"
	"os"
	"runtime/debug"

	"github.com/JonathanJiWu/ebook_sync/internal/model"
)

// MaxSourceBytes is the largest file accepted (schema limit).
const MaxSourceBytes = 300 << 20

// MaxSource is the largest file that this program takes. One that was told to
// get along with little memory (GOMEMLIMIT, as in fly.toml) takes a quarter of
// that at most: while a book is converted, it is in memory three times, and a
// server that runs out of memory is killed.
func MaxSource() int64 { return min(MaxSourceBytes, debug.SetMemoryLimit(-1)/4) }

func tooLarge() error {
	most, why := MaxSource(), ""
	if most < MaxSourceBytes {
		why = ", the most that this server has memory for"
	}
	return model.Rejectf("FMT-004", model.RejectTooLarge, "The file is larger than %d MB%s.", most>>20, why)
}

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
	return Read(f, fi.Size())
}

// Read reads a book of size bytes (-1: not known), and refuses one that is too
// large.
func Read(r io.Reader, size int64) ([]byte, error) {
	if size > MaxSource() {
		return nil, tooLarge()
	}
	return read(r, size, MaxSource())
}

func read(r io.Reader, size, limit int64) ([]byte, error) {
	data := make([]byte, 0, min(max(size, 0), limit)+512)
	for {
		n, err := r.Read(data[len(data):cap(data)])
		data = data[:len(data)+n]
		switch {
		case int64(len(data)) > limit:
			return nil, tooLarge()
		case err == io.EOF:
			return data, nil
		case err != nil:
			return nil, err
		case len(data) == cap(data):
			data = append(data, 0)[:len(data)]
		}
	}
}
