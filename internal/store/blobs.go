package store

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"time"
)

// ErrDamaged says that a stored file is not what was once stored.
var ErrDamaged = errors.New("the stored file is damaged")

// Blobs is an immutable content-addressed store: blobs/sha256/ab/cd/<hash>.
type Blobs struct {
	dir string
}

var shaRE = regexp.MustCompile(`^[0-9a-f]{64}$`)

// OpenBlobs opens (creating if needed) a blob store rooted at dir.
func OpenBlobs(dir string) (*Blobs, error) {
	if err := os.MkdirAll(filepath.Join(dir, "sha256"), 0o700); err != nil {
		return nil, err
	}
	b := &Blobs{dir: dir}
	return b, os.MkdirAll(b.tmp(), 0o700)
}

// tmp is the folder of files that are not, or no longer, in the store.
func (b *Blobs) tmp() string { return filepath.Join(b.dir, "tmp") }

// Path returns the on-disk path of a blob (which may not exist).
func (b *Blobs) Path(sum string) string {
	if !shaRE.MatchString(sum) {
		return filepath.Join(b.dir, "invalid")
	}
	return filepath.Join(b.dir, "sha256", sum[0:2], sum[2:4], sum)
}

// SHA256Hex returns the lower-case hex SHA-256 of data.
func SHA256Hex(data []byte) string {
	s := sha256.Sum256(data)
	return hex.EncodeToString(s[:])
}

// Put stores data and returns its SHA-256. Writing is atomic: temp file, fsync,
// rename. A damaged blob with this hash is replaced.
func (b *Blobs) Put(data []byte) (string, error) {
	sum := SHA256Hex(data)
	if b.Verify(sum) == nil {
		return sum, nil
	}
	dst := b.Path(sum)
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return "", err
	}
	f, err := os.CreateTemp(b.tmp(), "put-*")
	if err != nil {
		return "", err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if _, err := f.Write(data); err != nil {
		f.Close()
		return "", err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return "", err
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	if err := rename(tmp, dst); err != nil {
		return "", err
	}
	return sum, nil
}

// Get reads a whole blob and verifies its hash.
func (b *Blobs) Get(sum string) ([]byte, error) {
	data, err := os.ReadFile(b.Path(sum))
	if err != nil {
		return nil, err
	}
	if SHA256Hex(data) != sum {
		return nil, fmt.Errorf("blob %s: %w", sum, ErrDamaged)
	}
	return data, nil
}

// OpenWhole opens a blob for streaming, after checking that it is whole.
func (b *Blobs) OpenWhole(sum string) (*os.File, error) {
	f, err := os.Open(b.Path(sum))
	if err != nil {
		return nil, err
	}
	if err = checkBlob(f, sum); err == nil {
		_, err = f.Seek(0, io.SeekStart)
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// Has reports whether a blob exists.
func (b *Blobs) Has(sum string) bool {
	_, err := os.Stat(b.Path(sum))
	return err == nil
}

// Verify reports what is wrong with a blob: that it is damaged, or missing.
func (b *Blobs) Verify(sum string) error {
	f, err := os.Open(b.Path(sum))
	if err != nil {
		return err
	}
	defer f.Close()
	return checkBlob(f, sum)
}

// checkBlob reads a blob to its end. One that the disk cannot read is damaged too.
func checkBlob(f *os.File, sum string) error {
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return fmt.Errorf("blob %s: %w: %w", sum, ErrDamaged, err)
	}
	if hex.EncodeToString(h.Sum(nil)) != sum {
		return fmt.Errorf("blob %s: %w", sum, ErrDamaged)
	}
	return nil
}

// SetAside takes a damaged blob out of the store. Sweep deletes it 30 days
// later.
func (b *Blobs) SetAside(sum string) error {
	aside := filepath.Join(b.tmp(), sum+".corrupt")
	if err := rename(b.Path(sum), aside); err != nil {
		return err
	}
	now := time.Now()
	return os.Chtimes(aside, now, now)
}

// Remove deletes a blob (garbage collection).
func (b *Blobs) Remove(sum string) error { return os.Remove(b.Path(sum)) }

// Walk calls fn for every stored blob hash.
func (b *Blobs) Walk(fn func(sum string, fi os.FileInfo)) error {
	return filepath.Walk(filepath.Join(b.dir, "sha256"), func(p string, fi os.FileInfo, err error) error {
		if err != nil || fi.IsDir() {
			return nil
		}
		if shaRE.MatchString(fi.Name()) {
			fn(fi.Name(), fi)
		}
		return nil
	})
}
