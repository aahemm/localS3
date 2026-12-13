package store

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func testStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestBucketCreateAndExists(t *testing.T) {
	s := testStore(t)
	if err := s.CreateBucket("photos"); err != nil {
		t.Fatal(err)
	}
	ok, err := s.BucketExists("photos")
	if err != nil || !ok {
		t.Fatalf("exists = %v err = %v", ok, err)
	}
	if err := s.CreateBucket("photos"); !errors.Is(err, ErrBucketExists) {
		t.Fatalf("duplicate create err = %v", err)
	}
	ok, err = s.BucketExists("missing")
	if err != nil || ok {
		t.Fatalf("missing exists = %v err = %v", ok, err)
	}
	// A name that would escape the data directory is not a bucket.
	if _, err := s.BucketExists(".."); err != nil || ok {
		t.Fatalf("dotdot err = %v", err)
	}
	if err := s.CreateBucket("a/b"); err == nil {
		t.Fatal("slash bucket accepted")
	}
	if _, err := s.Object("..", "x"); !errors.Is(err, ErrNoSuchBucket) {
		t.Fatalf("dotdot object err = %v", err)
	}
}

func publish(t *testing.T, s *Store, bucket, key, body string, pre Precondition) error {
	t.Helper()
	f, err := s.TempFile(bucket)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = f.Close()
		_ = os.Remove(f.Name())
	}()
	if _, err := f.WriteString(body); err != nil {
		t.Fatal(err)
	}
	if err := f.Sync(); err != nil {
		t.Fatal(err)
	}
	return s.Publish(bucket, key, f.Name(), Object{
		Key: key, Size: int64(len(body)), ETag: "etag", ContentType: "text/plain",
		UserMetadata: map[string]string{}, Tags: map[string]string{},
	}, pre)
}

func TestPublishAndOpenObject(t *testing.T) {
	s := testStore(t)
	if err := s.CreateBucket("photos"); err != nil {
		t.Fatal(err)
	}
	if err := publish(t, s, "photos", "hello.txt", "hello", Precondition{}); err != nil {
		t.Fatal(err)
	}
	obj, f, err := s.OpenObject("photos", "hello.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if obj.Key != "hello.txt" || obj.Size != 5 || obj.ContentType != "text/plain" || obj.File == "" {
		t.Fatalf("object %+v", obj)
	}
	got := make([]byte, obj.Size)
	if _, err := f.ReadAt(got, 0); err != nil {
		t.Fatal(err)
	}
	if string(got) != "hello" {
		t.Fatalf("bytes %q", got)
	}
	created := obj.CreatedAt

	// An overwrite keeps CreatedAt, bumps UpdatedAt, and names a new blob.
	firstBlob := obj.File
	time.Sleep(2 * time.Millisecond)
	if err := publish(t, s, "photos", "hello.txt", "hello!", Precondition{}); err != nil {
		t.Fatal(err)
	}
	next, err := s.Object("photos", "hello.txt")
	if err != nil {
		t.Fatal(err)
	}
	if !next.CreatedAt.Equal(created) {
		t.Fatalf("created moved: %v -> %v", created, next.CreatedAt)
	}
	if !next.UpdatedAt.After(created) {
		t.Fatalf("updated %v not after created %v", next.UpdatedAt, created)
	}
	if next.File == firstBlob {
		t.Fatal("overwrite reused the same blob")
	}
	if _, err := os.Stat(filepath.Join(s.objectDir("photos"), firstBlob)); err != nil {
		t.Fatalf("old blob removed at publish: %v", err)
	}
}

func TestPublishPreconditions(t *testing.T) {
	s := testStore(t)
	if err := s.CreateBucket("photos"); err != nil {
		t.Fatal(err)
	}
	if err := publish(t, s, "photos", "a.txt", "one", Precondition{}); err != nil {
		t.Fatal(err)
	}
	if err := publish(t, s, "photos", "a.txt", "two", Precondition{IfNoneMatch: true}); !errors.Is(err, ErrCondition) {
		t.Fatalf("if-none-match err = %v", err)
	}
	if err := publish(t, s, "photos", "a.txt", "two", Precondition{IfMatch: "nope"}); !errors.Is(err, ErrCondition) {
		t.Fatalf("if-match err = %v", err)
	}
	if err := publish(t, s, "photos", "a.txt", "two", Precondition{IfMatch: "etag"}); err != nil {
		t.Fatal(err)
	}
	obj, err := s.Object("photos", "a.txt")
	if err != nil || obj.Size != 3 {
		t.Fatalf("after if-match publish: %+v err = %v", obj, err)
	}
}

func TestMissingBucketAndKey(t *testing.T) {
	s := testStore(t)
	if _, err := s.Object("photos", "a.txt"); !errors.Is(err, ErrNoSuchBucket) {
		t.Fatalf("missing bucket err = %v", err)
	}
	if err := s.CreateBucket("photos"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Object("photos", "a.txt"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing key err = %v", err)
	}
	if _, _, err := s.OpenObject("photos", "a.txt"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("open missing key err = %v", err)
	}
	if _, err := s.TempFile("photos"); err != nil {
		t.Fatalf("temp file err = %v", err)
	}
	if _, err := s.TempFile("missing"); !errors.Is(err, ErrNoSuchBucket) {
		t.Fatalf("temp missing bucket err = %v", err)
	}
}

func TestSweep(t *testing.T) {
	s := testStore(t)
	if err := s.CreateBucket("photos"); err != nil {
		t.Fatal(err)
	}
	dir := s.objectDir("photos")
	old := time.Now().Add(-48 * time.Hour)
	fresh := time.Now()

	// A published object: its blob is kept.
	if err := publish(t, s, "photos", "kept.txt", "hello", Precondition{}); err != nil {
		t.Fatal(err)
	}
	obj, err := s.Object("photos", "kept.txt")
	if err != nil {
		t.Fatal(err)
	}
	blob := filepath.Join(dir, obj.File)
	if err := os.Chtimes(blob, old, old); err != nil {
		t.Fatal(err)
	}

	staleBlob := filepath.Join(dir, objectName("swept.txt")+".deadbeef.blob")
	if err := os.WriteFile(staleBlob, []byte("orphan"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(staleBlob, old, old); err != nil {
		t.Fatal(err)
	}

	freshOrphan := filepath.Join(dir, objectName("fresh.txt")+".feedface.blob")
	if err := os.WriteFile(freshOrphan, []byte("in flight"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(freshOrphan, fresh, fresh); err != nil {
		t.Fatal(err)
	}

	oldScratch, err := os.CreateTemp(dir, ".tmp-")
	if err != nil {
		t.Fatal(err)
	}
	oldScratch.Close()
	if err := os.Chtimes(oldScratch.Name(), old, old); err != nil {
		t.Fatal(err)
	}

	newScratch, err := os.CreateTemp(dir, ".tmp-")
	if err != nil {
		t.Fatal(err)
	}
	newScratch.Close()
	if err := os.Chtimes(newScratch.Name(), fresh, fresh); err != nil {
		t.Fatal(err)
	}

	if err := s.Sweep(24*time.Hour, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(blob); err != nil {
		t.Fatalf("published blob swept: %v", err)
	}
	if _, err := os.Stat(staleBlob); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale blob kept: %v", err)
	}
	if _, err := os.Stat(freshOrphan); err != nil {
		t.Fatalf("fresh orphan swept: %v", err)
	}
	if _, err := os.Stat(oldScratch.Name()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("old scratch kept: %v", err)
	}
	if _, err := os.Stat(newScratch.Name()); err != nil {
		t.Fatalf("fresh scratch swept: %v", err)
	}
}

// A record that cannot be parsed is never a reason to delete its blob.
func TestSweepKeepsBlobWithCorruptRecord(t *testing.T) {
	s := testStore(t)
	if err := s.CreateBucket("photos"); err != nil {
		t.Fatal(err)
	}
	dir := s.objectDir("photos")
	old := time.Now().Add(-48 * time.Hour)
	blob := filepath.Join(dir, objectName("x.txt")+".cafebabe.blob")
	if err := os.WriteFile(blob, []byte("bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(blob, old, old); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, objectName("x.txt")+".json"), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := s.Sweep(24*time.Hour, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(blob); err != nil {
		t.Fatalf("blob with corrupt record swept: %v", err)
	}
}
