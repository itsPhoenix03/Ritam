package changes

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func openStore(t *testing.T) (*BlobStore, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "blobs")
	b, err := OpenBlobStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Close() })
	return b, dir
}

func put(t *testing.T, b *BlobStore, content string) string {
	t.Helper()
	h, n, err := b.Put(strings.NewReader(content))
	if err != nil {
		t.Fatal(err)
	}
	if n != int64(len(content)) {
		t.Fatalf("Put(%q) reported %d bytes", content, n)
	}
	return h
}

func readBlob(b *BlobStore, hash string) ([]byte, error) {
	r, err := b.Open(hash)
	if err != nil {
		return nil, err
	}
	data, err := io.ReadAll(r)
	if cerr := r.Close(); err == nil {
		err = cerr
	}
	return data, err
}

// blobFiles lists the files under the store's sha256 folder, relative to
// the store, in slash form.
func blobFiles(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	_ = filepath.WalkDir(filepath.Join(dir, blobsDir), func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(dir, p)
			out = append(out, filepath.ToSlash(rel))
		}
		return nil
	})
	return out
}

func tempFiles(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(dir, tempDir))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

// TestBlobRoundTrip: content goes in, its hash comes out in the sha256:<hex>
// form, the blob sits at sha256/<2 hex>/<62 hex>.gz compressed with gzip,
// and reads back byte for byte.
func TestBlobRoundTrip(t *testing.T) {
	b, dir := openStore(t)
	content := strings.Repeat("hello, blob store\n", 100)
	h := put(t, b, content)
	if h != HashOf([]byte(content)) {
		t.Fatalf("hash %s, want the sha256 of the uncompressed bytes %s", h, HashOf([]byte(content)))
	}
	hx := strings.TrimPrefix(h, HashPrefix)
	want := blobsDir + "/" + hx[:2] + "/" + hx[2:] + blobExt
	if got := blobFiles(t, dir); len(got) != 1 || got[0] != want {
		t.Fatalf("blobs on disk %v, want [%s]", got, want)
	}
	raw, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(want)))
	if err != nil {
		t.Fatal(err)
	}
	zr, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("the blob is not gzip: %v", err)
	}
	if plain, _ := io.ReadAll(zr); string(plain) != content {
		t.Fatal("the blob does not decompress to the content")
	}
	if len(raw) >= len(content) {
		t.Errorf("repetitive content is stored compressed: %d bytes for %d", len(raw), len(content))
	}
	got, err := readBlob(b, h)
	if err != nil || string(got) != content {
		t.Fatalf("read back %q, %v", got, err)
	}
	if !b.Has(h) || b.Verify(h) != nil {
		t.Errorf("a stored blob is had and verifies: %v %v", b.Has(h), b.Verify(h))
	}
	if b.Has(HashOf([]byte("never stored"))) {
		t.Error("content never stored is not had")
	}
	if tmp := tempFiles(t, dir); len(tmp) != 0 {
		t.Errorf("no temporary file is left behind: %v", tmp)
	}
	empty := put(t, b, "")
	if got, err := readBlob(b, empty); err != nil || len(got) != 0 {
		t.Errorf("empty content round-trips: %q %v", got, err)
	}
}

// TestBlobPutFile: a file's content is stored as Put stores it; a folder
// is not a file and is refused.
func TestBlobPutFile(t *testing.T) {
	b, _ := openStore(t)
	p := filepath.Join(t.TempDir(), "a.txt")
	if err := os.WriteFile(p, []byte("file content"), 0o600); err != nil {
		t.Fatal(err)
	}
	h, n, err := b.PutFile(p)
	if err != nil || h != HashOf([]byte("file content")) || n != 12 {
		t.Fatalf("PutFile = %s %d %v", h, n, err)
	}
	if _, _, err := b.PutFile(t.TempDir()); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Errorf("a folder is refused: %v", err)
	}
	if _, _, err := b.PutFile(filepath.Join(t.TempDir(), "missing")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a missing file is an error: %v", err)
	}
}

// TestBlobDedup: the same content stored twice is one blob, and the
// second Put leaves nothing behind.
func TestBlobDedup(t *testing.T) {
	b, dir := openStore(t)
	h1 := put(t, b, "same content")
	h2 := put(t, b, "same content")
	if h1 != h2 {
		t.Fatalf("the same content got two hashes: %s %s", h1, h2)
	}
	if got := blobFiles(t, dir); len(got) != 1 {
		t.Errorf("one blob for one content, got %v", got)
	}
	if tmp := tempFiles(t, dir); len(tmp) != 0 {
		t.Errorf("the second copy's temporary file is removed: %v", tmp)
	}
	put(t, b, "other content")
	if got := blobFiles(t, dir); len(got) != 2 {
		t.Errorf("different content is a second blob: %v", got)
	}
}

// TestBlobConcurrentPut: ten goroutines storing the same content at once all
// succeed with the same hash, and one sound blob remains.
func TestBlobConcurrentPut(t *testing.T) {
	b, dir := openStore(t)
	content := strings.Repeat("concurrent ", 10000)
	var wg sync.WaitGroup
	hashes := make([]string, 10)
	errs := make([]error, 10)
	for i := range 10 {
		wg.Go(func() { hashes[i], _, errs[i] = b.Put(strings.NewReader(content)) })
	}
	wg.Wait()
	for i := range 10 {
		if errs[i] != nil || hashes[i] != HashOf([]byte(content)) {
			t.Errorf("Put %d: %s %v", i, hashes[i], errs[i])
		}
	}
	if got := blobFiles(t, dir); len(got) != 1 {
		t.Errorf("one blob, got %v", got)
	}
	if err := b.Verify(HashOf([]byte(content))); err != nil {
		t.Error(err)
	}
	if tmp := tempFiles(t, dir); len(tmp) != 0 {
		t.Errorf("no temporary file is left behind: %v", tmp)
	}
}

// age sets a blob's time to long ago, as if it had been stored then.
func age(t *testing.T, dir, hash string, ago time.Duration) {
	t.Helper()
	name, err := blobName(hash)
	if err != nil {
		t.Fatal(err)
	}
	then := time.Now().Add(-ago)
	if err := os.Chtimes(filepath.Join(dir, filepath.FromSlash(name)), then, then); err != nil {
		t.Fatal(err)
	}
}

// TestBlobGC: only blobs that nothing keeps and that are older than the
// limit go. A file in the store that is not named as a blob stays, and so
// does a temporary file a Put may still be writing.
func TestBlobGC(t *testing.T) {
	b, dir := openStore(t)
	kept, old, young := put(t, b, "kept"), put(t, b, "old"), put(t, b, "young")
	age(t, dir, kept, 48*time.Hour)
	age(t, dir, old, 48*time.Hour)
	age(t, dir, young, 30*time.Minute)
	stray := filepath.Join(dir, blobsDir, "ab", "notes.txt")
	_ = os.MkdirAll(filepath.Dir(stray), 0o700)
	_ = os.WriteFile(stray, []byte("not a blob"), 0o600)
	oldStray := filepath.Join(dir, blobsDir, "ab", strings.Repeat("0", 62)) // a blob's name without .gz
	_ = os.WriteFile(oldStray, []byte("not a blob either"), 0o600)
	then := time.Now().Add(-48 * time.Hour)
	_ = os.Chtimes(oldStray, then, then)
	freshTemp := filepath.Join(dir, tempDir, "put-fresh.tmp")
	_ = os.WriteFile(freshTemp, []byte("being written"), 0o600)

	asked := map[string]bool{}
	removed, err := b.GC(context.Background(), func(h string) bool { asked[h] = true; return h == kept }, time.Hour)
	if err != nil || removed != 1 {
		t.Fatalf("GC removed %d, %v; want only the old unkept blob", removed, err)
	}
	if b.Has(old) {
		t.Error("the old blob nothing keeps is gone")
	}
	if _, err := readBlob(b, old); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a removed blob cannot be opened: %v", err)
	}
	for _, h := range []string{kept, young} {
		if !b.Has(h) || b.Verify(h) != nil {
			t.Errorf("%s stays", h)
		}
	}
	for _, p := range []string{stray, oldStray, freshTemp} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("%s is not GC's to remove: %v", p, err)
		}
	}
	if !asked[kept] || !asked[old] {
		t.Errorf("keep is asked about every blob: %v", asked)
	}

	// With no age limit at all, a temporary file is still spared for an
	// hour, while one a crashed Put left long ago goes.
	staleTemp := filepath.Join(dir, tempDir, "put-stale.tmp")
	_ = os.WriteFile(staleTemp, []byte("left by a crash"), 0o600)
	_ = os.Chtimes(staleTemp, then, then)
	if _, err := b.GC(context.Background(), func(string) bool { return true }, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(freshTemp); err != nil {
		t.Errorf("a young temporary file stays: %v", err)
	}
	if _, err := os.Stat(staleTemp); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a stale temporary file goes: %v", err)
	}
}

// TestBlobGCSparesContentStoredAgain: a Put of content whose blob is old
// makes it new again, so GC does not take content that was just asked for.
func TestBlobGCSparesContentStoredAgain(t *testing.T) {
	b, dir := openStore(t)
	h := put(t, b, "stored twice")
	age(t, dir, h, 48*time.Hour)
	put(t, b, "stored twice")
	if removed, err := b.GC(context.Background(), func(string) bool { return false }, time.Hour); err != nil || removed != 0 {
		t.Fatalf("GC removed %d, %v; the blob was stored again just now", removed, err)
	}
	if !b.Has(h) {
		t.Error("the blob stays")
	}
}

// TestBlobGCStopsWithItsContext: a cancelled GC returns the context's error
// and removes nothing.
func TestBlobGCStopsWithItsContext(t *testing.T) {
	b, dir := openStore(t)
	h := put(t, b, "old")
	age(t, dir, h, 48*time.Hour)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	removed, err := b.GC(ctx, func(string) bool { return false }, time.Hour)
	if !errors.Is(err, context.Canceled) || removed != 0 || !b.Has(h) {
		t.Errorf("GC = %d, %v; the blob is still there: %v", removed, err, b.Has(h))
	}
}

// TestBlobCorruptDetected: a flipped byte, a blob cut short, and a sound
// gzip file of other content planted under the blob's name are all refused
// on reading, and the next Put of the content repairs the blob.
func TestBlobCorruptDetected(t *testing.T) {
	content := strings.Repeat("precious pre-image\n", 50)
	other := func() []byte {
		var buf bytes.Buffer
		zw := gzip.NewWriter(&buf)
		_, _ = zw.Write([]byte("planted content"))
		_ = zw.Close()
		return buf.Bytes()
	}()
	for _, tc := range []struct {
		name   string
		damage func([]byte) []byte
	}{
		{"flipped byte", func(raw []byte) []byte { raw[len(raw)/2] ^= 0xff; return raw }},
		{"cut short", func(raw []byte) []byte { return raw[:len(raw)-6] }},
		{"planted", func([]byte) []byte { return other }},
		{"not gzip", func([]byte) []byte { return []byte("plain text") }},
		{"empty", func([]byte) []byte { return nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, dir := openStore(t)
			h := put(t, b, content)
			name, _ := blobName(h)
			p := filepath.Join(dir, filepath.FromSlash(name))
			raw, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, tc.damage(raw), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := b.Verify(h); !errors.Is(err, ErrCorrupt) {
				t.Errorf("Verify = %v, want ErrCorrupt", err)
			}
			if data, err := readBlob(b, h); !errors.Is(err, ErrCorrupt) {
				t.Errorf("reading it back ends in %v (%d bytes), want ErrCorrupt", err, len(data))
			}
			if put(t, b, content) != h {
				t.Fatal("same content, same hash")
			}
			if err := b.Verify(h); err != nil {
				t.Errorf("storing the content again repairs the blob: %v", err)
			}
		})
	}
}

// TestBlobBadHashRefused: a hash that is not sha256: and 64 lower-case hex
// digits never reaches the disk, so none can name a file outside the store
// or one the store did not write.
func TestBlobBadHashRefused(t *testing.T) {
	b, dir := openStore(t)
	h := put(t, b, "x")
	hx := strings.TrimPrefix(h, HashPrefix)
	// A file the bad hashes below would reach, were they let through.
	outside := filepath.Join(filepath.Dir(dir), "outside.gz")
	_ = os.WriteFile(outside, []byte("x"), 0o600)
	for _, bad := range []string{
		"",
		hx,                                   // no prefix
		"md5:" + hx,                          // another algorithm
		HashPrefix + hx[:63],                 // too short
		HashPrefix + hx + "0",                // too long
		HashPrefix + strings.ToUpper(hx),     // upper case is not the store's form
		HashPrefix + "../../" + hx[6:],       // a path
		HashPrefix + hx[:60] + "/../",        // a path at the end
		HashPrefix + strings.Repeat("g", 64), // not hex
	} {
		if b.Has(bad) {
			t.Errorf("Has(%q)", bad)
		}
		if _, err := b.Open(bad); !errors.Is(err, ErrBadHash) {
			t.Errorf("Open(%q) = %v, want ErrBadHash", bad, err)
		}
		if err := b.Verify(bad); !errors.Is(err, ErrBadHash) {
			t.Errorf("Verify(%q) = %v, want ErrBadHash", bad, err)
		}
	}
}

// TestBlobNotAFileIsNotHad: a folder where a blob would be is not a blob.
func TestBlobNotAFileIsNotHad(t *testing.T) {
	b, dir := openStore(t)
	h := HashOf([]byte("never stored"))
	name, _ := blobName(h)
	if err := os.MkdirAll(filepath.Join(dir, filepath.FromSlash(name)), 0o700); err != nil {
		t.Fatal(err)
	}
	if b.Has(h) {
		t.Error("a folder under a blob's name is not the blob")
	}
	if err := b.Verify(h); err == nil {
		t.Error("nor does it verify")
	}
}

// TestBlobThousandFiles: the acceptance check. A thousand small files are
// stored and read back with equal hashes. Eight goroutines share the work,
// which also stores different content at once: on Windows a virus scanner
// looks at every new file, which takes milliseconds each, one at a time.
func TestBlobThousandFiles(t *testing.T) {
	if testing.Short() {
		t.Skip("stores and reads a thousand files")
	}
	b, _ := openStore(t)
	src := t.TempDir()
	paths := make([]string, 1000)
	want := make([]string, 1000)
	for i := range paths {
		paths[i] = filepath.Join(src, fmt.Sprintf("f%04d.txt", i))
		content := fmt.Sprintf("file %d\n%s", i, strings.Repeat("x", i%97))
		if err := os.WriteFile(paths[i], []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		want[i] = HashOf([]byte(content))
	}
	each := func(do func(i int) error) {
		t.Helper()
		var wg sync.WaitGroup
		errs := make([]error, len(paths))
		for w := range 8 {
			wg.Go(func() {
				for i := w; i < len(paths); i += 8 {
					errs[i] = do(i)
				}
			})
		}
		wg.Wait()
		if err := errors.Join(errs...); err != nil {
			t.Fatal(err)
		}
	}
	each(func(i int) error {
		if got, _, err := b.PutFile(paths[i]); err != nil || got != want[i] {
			return fmt.Errorf("PutFile(%s) = %s %v, want %s", paths[i], got, err, want[i])
		}
		return nil
	})
	each(func(i int) error {
		if data, err := readBlob(b, want[i]); err != nil || HashOf(data) != want[i] {
			return fmt.Errorf("%s reads back with hash %s, %v; want %s", paths[i], HashOf(data), err, want[i])
		}
		return nil
	})
}
