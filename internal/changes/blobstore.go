// Package changes keeps track of what agents change in a workspace. File
// contents are stored once each, by the hash of their bytes, in a blob
// store in the project's hidden folder, so that a change can still be shown
// and undone after the turn that made it.
package changes

import (
	"compress/flate"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"math/rand/v2"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"ritam/internal/fsutil"
)

// HashPrefix starts every content hash: "sha256:<64 hex digits>", the form
// domain.FileChange holds, so that a hash says which algorithm made it.
const HashPrefix = "sha256:"

var (
	// ErrBadHash is a hash that is not HashPrefix and 64 lower-case hex
	// digits. A hash can come from stored records an agent may have
	// touched, so it is checked before it becomes part of a path.
	ErrBadHash = errors.New("changes: not a sha256 content hash")
	// ErrCorrupt is a stored blob that no longer reads back as the content
	// its name promises: damaged on disk, cut short by a crash, or written
	// there by something other than the store.
	ErrCorrupt = errors.New("changes: blob does not match its hash")
)

// The store's layout under its folder.
const (
	blobsDir = "sha256"
	tempDir  = "tmp"
	blobExt  = ".gz"
	// tempGrace is the least age at which GC takes a temporary file for one
	// a crashed Put left behind; a Put still writing its file is younger.
	tempGrace = time.Hour
)

// BlobStore keeps file contents by the SHA-256 of their bytes, each
// compressed with gzip, at sha256/<first 2 hex>/<other 62 hex>.gz under its
// folder, normally <workspace>/.ritam/blobs.
//
// Every file is reached through an os.Root on that folder, so a link put
// inside the store cannot lead a read, a write or a removal outside it.
// Every read checks the content against its hash, so a blob that was
// damaged or planted is refused rather than handed out as the original.
//
// One ritam works on a workspace at a time (the database lock), so the
// store remembers which blobs it has seen in memory and does not ask the
// disk again; a blob deleted behind its back is found missing when it is
// opened.
type BlobStore struct {
	dir  string
	root *os.Root

	// gate keeps GC from removing a blob between Put finding it already
	// stored and Put refreshing its time: Put holds it shared, each removal
	// exclusively. Without it a Put could report content as stored that GC
	// was deleting.
	gate sync.RWMutex

	mu    sync.Mutex
	known map[string]bool
}

// OpenBlobStore opens the blob store in dir, creating the folder if needed.
// Close releases it.
func OpenBlobStore(dir string) (*BlobStore, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("changes: blob store %s: %w", dir, err)
	}
	if err := os.MkdirAll(filepath.Join(abs, tempDir), 0o700); err != nil {
		return nil, fmt.Errorf("changes: blob store %s: %w", abs, err)
	}
	root, err := os.OpenRoot(abs)
	if err != nil {
		return nil, fmt.Errorf("changes: blob store %s: %w", abs, err)
	}
	return &BlobStore{dir: abs, root: root, known: map[string]bool{}}, nil
}

// Close releases the store's folder.
func (b *BlobStore) Close() error { return b.root.Close() }

// HashOf is the content hash of data, in the form the store names blobs by.
func HashOf(data []byte) string {
	sum := sha256.Sum256(data)
	return HashPrefix + hex.EncodeToString(sum[:])
}

func hashName(h hash.Hash) string { return HashPrefix + hex.EncodeToString(h.Sum(nil)) }

// gzipWriters holds compressors for reuse: making one costs far more than
// compressing a small file with it, and a snapshot stores thousands.
var gzipWriters = sync.Pool{New: func() any {
	zw, _ := gzip.NewWriterLevel(nil, gzip.BestSpeed) // a valid level never fails
	return zw
}}

// blobName is where the blob for hash is kept, relative to the store's
// folder. Anything but a well-formed hash is refused before it becomes part
// of a path, so no hash can name a file outside the store or one the store
// would not have written.
func blobName(hash string) (string, error) {
	hx, ok := strings.CutPrefix(hash, HashPrefix)
	if !ok || len(hx) != 2*sha256.Size || !lowerHex(hx) {
		return "", fmt.Errorf("%w: %q", ErrBadHash, hash)
	}
	return blobsDir + "/" + hx[:2] + "/" + hx[2:] + blobExt, nil
}

func lowerHex(s string) bool {
	for i := 0; i < len(s); i++ {
		if c := s[i]; (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// Put stores what r yields and returns its hash and length, both of the
// bytes read, not of the compressed blob. The bytes are hashed and
// compressed in one pass into a temporary file in the store, which is then
// renamed into place, so a reader never meets half a blob. Content stored
// before is kept once. A blob already there is read back first, and one
// that no longer matches its name is replaced with the content just read.
//
// The blob is not flushed to disk before the rename: flushing every file
// would make the first snapshot of a large workspace many times slower. A
// power cut can therefore leave a damaged blob, which every read detects
// and the next Put of the same content repairs; the files in the workspace
// are never at stake.
func (b *BlobStore) Put(r io.Reader) (hash string, size int64, err error) {
	tmp, f, err := b.createTemp()
	if err != nil {
		return "", 0, fmt.Errorf("changes: store blob: %w", err)
	}
	h := sha256.New()
	zw := gzipWriters.Get().(*gzip.Writer)
	zw.Reset(f)
	size, err = io.Copy(io.MultiWriter(h, zw), r)
	if cerr := zw.Close(); err == nil {
		err = cerr
	}
	gzipWriters.Put(zw)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = b.root.Remove(tmp)
		return "", 0, fmt.Errorf("changes: store blob: %w", err)
	}
	hash = hashName(h)
	if err := b.place(tmp, hash); err != nil {
		return "", 0, fmt.Errorf("changes: store blob %s: %w", hash, err)
	}
	return hash, size, nil
}

// PutFile stores the content of the file at path, as Put does. Only a file
// is read: a pipe or device put where a file was would block or never end,
// so anything else is refused, and on Unix the open does not wait for a
// pipe's writer.
func (b *BlobStore) PutFile(path string) (hash string, size int64, err error) {
	f, err := os.OpenFile(path, os.O_RDONLY|openNoWait, 0)
	if err != nil {
		return "", 0, fmt.Errorf("changes: store %s: %w", path, err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return "", 0, fmt.Errorf("changes: store %s: %w", path, err)
	}
	if !fileLike(fi.Mode()) {
		return "", 0, fmt.Errorf("changes: store %s: not a regular file (%s)", path, fi.Mode().Type())
	}
	return b.Put(f)
}

// place moves the temporary file tmp, holding the content of hash, to the
// blob's name, unless a sound copy is there already.
func (b *BlobStore) place(tmp, hash string) error {
	name, err := blobName(hash)
	if err != nil {
		_ = b.root.Remove(tmp)
		return err
	}
	b.gate.RLock()
	defer b.gate.RUnlock()
	// A copy already there is kept only when it reads back as the content
	// and its time can be made new: GC removes only blobs older than its
	// limit, and this content was asked for just now. Otherwise the fresh
	// copy replaces it, which renews the time as well.
	now := time.Now()
	if b.check(name, hash) == nil && b.root.Chtimes(name, now, now) == nil {
		_ = b.root.Remove(tmp)
		b.remember(hash)
		return nil
	}
	if err := b.root.MkdirAll(path.Dir(name), 0o700); err != nil {
		_ = b.root.Remove(tmp)
		return err
	}
	if err := fsutil.RetryInUse(func() error { return b.root.Rename(tmp, name) }); err != nil {
		_ = b.root.Remove(tmp)
		// Another Put of the same content may have renamed its copy into
		// place first and still be reading it back.
		if b.check(name, hash) != nil {
			return err
		}
	}
	b.remember(hash)
	return nil
}

// createTemp makes a new file in the store's temporary folder and returns
// its name in the store.
func (b *BlobStore) createTemp() (string, *os.File, error) {
	for range 100 {
		name := tempDir + "/put-" + strconv.FormatUint(rand.Uint64(), 36) + ".tmp"
		f, err := b.root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, fs.ErrNotExist) {
			// The temporary folder was removed under the store; make it
			// again and try another name.
			if err := b.root.MkdirAll(tempDir, 0o700); err != nil {
				return "", nil, err
			}
			continue
		}
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		return name, f, err
	}
	return "", nil, errors.New("no free name for a temporary file")
}

// Has reports whether a blob for hash is stored. It does not read the blob
// back; Open and Verify do.
func (b *BlobStore) Has(hash string) bool {
	name, err := blobName(hash)
	if err != nil {
		return false
	}
	if b.knows(hash) {
		return true
	}
	fi, err := b.root.Lstat(name)
	if err != nil || !fi.Mode().IsRegular() {
		return false
	}
	b.remember(hash)
	return true
}

// Open returns the content stored for hash. The reader checks the content
// against the hash as it goes and, at the end, returns an error wrapping
// ErrCorrupt instead of io.EOF when they differ, so whoever writes the
// content somewhere must not keep it until the reader has ended cleanly.
func (b *BlobStore) Open(hash string) (io.ReadCloser, error) {
	name, err := blobName(hash)
	if err != nil {
		return nil, err
	}
	r, err := b.open(name, hash)
	if err != nil {
		return nil, fmt.Errorf("changes: open blob %s: %w", hash, err)
	}
	return r, nil
}

// Verify reads the blob for hash back and reports an error wrapping
// ErrCorrupt when its content does not hash to its name.
func (b *BlobStore) Verify(hash string) error {
	name, err := blobName(hash)
	if err != nil {
		return err
	}
	if err := b.check(name, hash); err != nil {
		return fmt.Errorf("changes: verify blob %s: %w", hash, err)
	}
	return nil
}

// check reads the blob at name to the end and reports whether it is sound.
func (b *BlobStore) check(name, hash string) error {
	r, err := b.open(name, hash)
	if err != nil {
		return err
	}
	_, err = io.Copy(io.Discard, r)
	if cerr := r.Close(); err == nil {
		err = cerr
	}
	return err
}

func (b *BlobStore) open(name, hash string) (*blobReader, error) {
	f, err := b.root.Open(name)
	if err != nil {
		return nil, err
	}
	zr, err := gzip.NewReader(f)
	if err != nil {
		_ = f.Close()
		return nil, corrupt(hash, err)
	}
	return &blobReader{f: f, zr: zr, h: sha256.New(), hash: hash}, nil
}

// blobReader decompresses a blob and checks it against its hash.
type blobReader struct {
	f    *os.File
	zr   *gzip.Reader
	h    hash.Hash
	hash string
	err  error
}

func (r *blobReader) Read(p []byte) (int, error) {
	if r.err != nil {
		return 0, r.err
	}
	n, err := r.zr.Read(p)
	r.h.Write(p[:n])
	switch {
	case err == io.EOF:
		if hashName(r.h) != r.hash {
			r.err = fmt.Errorf("%w: %s reads back as %s", ErrCorrupt, r.hash, hashName(r.h))
		} else {
			r.err = io.EOF
		}
	case err != nil:
		r.err = corrupt(r.hash, err)
	}
	return n, r.err
}

func (r *blobReader) Close() error {
	_ = r.zr.Close()
	return r.f.Close()
}

// corrupt says why a blob could not be read: a compressed stream that is
// cut short or malformed is a damaged blob, anything else an error of the
// disk.
func corrupt(hash string, err error) error {
	var bad flate.CorruptInputError
	if errors.Is(err, gzip.ErrHeader) || errors.Is(err, gzip.ErrChecksum) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, io.EOF) || errors.As(err, &bad) {
		return fmt.Errorf("%w: %s: %v", ErrCorrupt, hash, err)
	}
	return err
}

// GC removes the blobs keep does not claim that are older than olderThan,
// and reports how many it removed. A blob's age is the time it was last
// stored, by its first Put or a later Put of the same content. Files in the
// store that are not named as blobs are left alone, and temporary files are
// taken only once they are older than olderThan and at least an hour old,
// as a crashed Put leaves them. GC stops when ctx ends, returning its error.
func (b *BlobStore) GC(ctx context.Context, keep func(hash string) bool, olderThan time.Duration) (removed int, err error) {
	now := time.Now()
	cutoff := now.Add(-olderThan)
	fsys := b.root.FS()
	dirs, err := fs.ReadDir(fsys, blobsDir)
	if errors.Is(err, fs.ErrNotExist) {
		dirs, err = nil, nil
	}
	if err != nil {
		return 0, fmt.Errorf("changes: blob gc: %w", err)
	}
	var errs []error
	for _, d := range dirs {
		if !d.IsDir() || len(d.Name()) != 2 || !lowerHex(d.Name()) {
			continue
		}
		files, err := fs.ReadDir(fsys, blobsDir+"/"+d.Name())
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, f := range files {
			if err := ctx.Err(); err != nil {
				return removed, err
			}
			rest, ok := strings.CutSuffix(f.Name(), blobExt)
			hash := HashPrefix + d.Name() + rest
			if !ok || !f.Type().IsRegular() {
				continue
			}
			if _, err := blobName(hash); err != nil || keep(hash) {
				continue
			}
			gone, err := b.collect(hash, cutoff)
			if err != nil {
				errs = append(errs, err)
			}
			if gone {
				removed++
			}
		}
	}
	b.sweepTemps(now.Add(-max(olderThan, tempGrace)))
	if err := errors.Join(errs...); err != nil {
		return removed, fmt.Errorf("changes: blob gc: %w", err)
	}
	return removed, nil
}

// collect removes the blob for hash if it was last stored before cutoff.
// The age is read again under the gate, since a Put may have renewed it
// since the folder was listed.
func (b *BlobStore) collect(hash string, cutoff time.Time) (bool, error) {
	name, _ := blobName(hash) // GC checked the hash
	b.gate.Lock()
	defer b.gate.Unlock()
	fi, err := b.root.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !fi.ModTime().Before(cutoff) {
		return false, nil
	}
	if err := fsutil.RetryInUse(func() error { return b.root.Remove(name) }); err != nil {
		return false, err
	}
	b.forget(hash)
	return true, nil
}

// sweepTemps removes the temporary files last written before cutoff. It is
// best effort: one that cannot go now goes at a later GC.
func (b *BlobStore) sweepTemps(cutoff time.Time) {
	entries, err := fs.ReadDir(b.root.FS(), tempDir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.Type().IsRegular() || !strings.HasPrefix(e.Name(), "put-") || !strings.HasSuffix(e.Name(), ".tmp") {
			continue
		}
		if fi, err := e.Info(); err == nil && fi.ModTime().Before(cutoff) {
			_ = b.root.Remove(tempDir + "/" + e.Name())
		}
	}
}

func (b *BlobStore) knows(hash string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.known[hash]
}

func (b *BlobStore) remember(hash string) {
	b.mu.Lock()
	b.known[hash] = true
	b.mu.Unlock()
}

func (b *BlobStore) forget(hash string) {
	b.mu.Lock()
	delete(b.known, hash)
	b.mu.Unlock()
}
