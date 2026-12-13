package objects

import (
	"bytes"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/aahemm/localS3/internal/store"
)

func testService(t *testing.T) (*Service, *store.Store) {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return &Service{Store: st}, st
}

func md5Sum(b []byte) []byte {
	sum := md5.Sum(b)
	return sum[:]
}

func putBody(svc *Service, bucket, key string, body []byte, mutate func(*Input)) error {
	in := Input{
		Bucket: bucket, Key: key, Body: bytes.NewReader(body),
		ContentLength: int64(len(body)), HasLength: true,
		ContentType: "application/octet-stream", StorageClass: "STANDARD",
	}
	if mutate != nil {
		mutate(&in)
	}
	_, err := svc.Put(in)
	return err
}

func readAllFile(f *os.File) ([]byte, error) {
	if _, err := f.Seek(0, 0); err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if _, err := buf.ReadFrom(f); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func scratchFiles(t *testing.T, st *store.Store, bucket string) []string {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(st.Root, "buckets", bucket, "objects", ".tmp-*"))
	if err != nil {
		t.Fatal(err)
	}
	return matches
}

func TestPutStoresObject(t *testing.T) {
	svc, st := testService(t)
	if err := st.CreateBucket("photos"); err != nil {
		t.Fatal(err)
	}
	body := []byte("0123456789")
	out, err := svc.Put(Input{
		Bucket: "photos", Key: "a.bin", Body: bytes.NewReader(body),
		ContentLength: int64(len(body)), HasLength: true,
		ContentType: "text/plain", StorageClass: "STANDARD",
		UserMetadata: map[string]string{"Author": "ada"}, Tags: map[string]string{"color": "blue"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if out.ETag != `"`+hex.EncodeToString(md5Sum(body))+`"` {
		t.Fatalf("etag %s", out.ETag)
	}
	obj, err := st.Object("photos", "a.bin")
	if err != nil {
		t.Fatal(err)
	}
	if obj.Size != 10 || obj.ContentType != "text/plain" || obj.UserMetadata["Author"] != "ada" || obj.Tags["color"] != "blue" {
		t.Fatalf("object %+v", obj)
	}
	// Drain through the read path: OpenObject returns (record, bytes, error).
	_, f, err := st.OpenObject("photos", "a.bin")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	got, err := readAllFile(f)
	if err != nil || string(got) != "0123456789" {
		t.Fatalf("bytes %q err %v", got, err)
	}
	if len(scratchFiles(t, st, "photos")) != 0 {
		t.Fatal("scratch file left behind")
	}
}

func TestPutBadDigestLeavesObjectUnchanged(t *testing.T) {
	svc, st := testService(t)
	if err := st.CreateBucket("photos"); err != nil {
		t.Fatal(err)
	}
	body := []byte("hello")
	if err := putBody(svc, "photos", "a.bin", body, nil); err != nil {
		t.Fatal(err)
	}
	err := putBody(svc, "photos", "a.bin", []byte("nope"), func(in *Input) {
		in.ContentMD5 = []byte("not-the-md5!!!!")
	})
	if !errors.Is(err, ErrBadDigest) {
		t.Fatalf("err = %v", err)
	}
	obj, err := st.Object("photos", "a.bin")
	if err != nil || obj.ETag != hex.EncodeToString(md5Sum(body)) {
		t.Fatalf("object changed: %+v err=%v", obj, err)
	}
	if len(scratchFiles(t, st, "photos")) != 0 {
		t.Fatal("failed upload left its scratch file")
	}
}

func TestPutPreconditions(t *testing.T) {
	svc, st := testService(t)
	if err := st.CreateBucket("photos"); err != nil {
		t.Fatal(err)
	}
	body := []byte("hello")
	if err := putBody(svc, "photos", "a.bin", body, nil); err != nil {
		t.Fatal(err)
	}
	obj, err := st.Object("photos", "a.bin")
	if err != nil {
		t.Fatal(err)
	}

	if err := putBody(svc, "photos", "a.bin", body, func(in *Input) { in.IfNoneMatch = true }); !errors.Is(err, ErrPrecondition) {
		t.Fatalf("if-none-match err = %v", err)
	}
	if err := putBody(svc, "photos", "a.bin", body, func(in *Input) { in.IfMatch = "wrong" }); !errors.Is(err, ErrPrecondition) {
		t.Fatalf("if-match err = %v", err)
	}
	if err := putBody(svc, "photos", "a.bin", body, func(in *Input) { in.IfMatch = obj.ETag }); err != nil {
		t.Fatalf("matching if-match err = %v", err)
	}
}

func TestPutTooLargeAndIncomplete(t *testing.T) {
	svc, st := testService(t)
	if err := st.CreateBucket("photos"); err != nil {
		t.Fatal(err)
	}
	// A declared Content-Length over the maximum is refused before the body
	// is read.
	big := Input{
		Bucket: "photos", Key: "big.bin", Body: bytes.NewReader([]byte("x")),
		ContentLength: int64(6) << 30, HasLength: true,
		ContentType: "application/octet-stream", StorageClass: "STANDARD",
	}
	if _, err := svc.Put(big); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("large err = %v", err)
	}
	// Declared length longer than the body.
	short := Input{
		Bucket: "photos", Key: "short.bin", Body: bytes.NewReader([]byte("abc")),
		ContentLength: 10, HasLength: true,
		ContentType: "application/octet-stream", StorageClass: "STANDARD",
	}
	if _, err := svc.Put(short); !errors.Is(err, ErrIncomplete) {
		t.Fatalf("short err = %v", err)
	}
	if _, err := st.Object("photos", "short.bin"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("short body published: %v", err)
	}
}

func TestGetConditionals(t *testing.T) {
	svc, st := testService(t)
	if err := st.CreateBucket("photos"); err != nil {
		t.Fatal(err)
	}
	if err := putBody(svc, "photos", "a.bin", []byte("hello"), nil); err != nil {
		t.Fatal(err)
	}
	obj, err := st.Object("photos", "a.bin")
	if err != nil {
		t.Fatal(err)
	}

	if _, err := svc.Get(GetInput{Bucket: "photos", Key: "a.bin", IfNoneMatch: []string{obj.ETag}}); !errors.Is(err, ErrNotModified) {
		t.Fatalf("if-none-match err = %v", err)
	}
	// A list matches when any entry names the current ETag. The `*` and
	// quote-stripping behavior of the header lives in the HTTP layer.
	if _, err := svc.Get(GetInput{Bucket: "photos", Key: "a.bin", IfNoneMatch: []string{"other", obj.ETag}}); !errors.Is(err, ErrNotModified) {
		t.Fatalf("if-none-match list err = %v", err)
	}
	if _, err := svc.Get(GetInput{Bucket: "photos", Key: "a.bin", IfMatch: []string{"wrong"}}); !errors.Is(err, ErrPrecondition) {
		t.Fatalf("if-match err = %v", err)
	}
	future := time.Now().Add(time.Hour)
	if _, err := svc.Get(GetInput{Bucket: "photos", Key: "a.bin", IfModifiedSince: future, HasModifiedSince: true}); !errors.Is(err, ErrNotModified) {
		t.Fatalf("if-modified-since err = %v", err)
	}
	past := time.Now().Add(-time.Hour)
	if _, err := svc.Get(GetInput{Bucket: "photos", Key: "a.bin", IfUnmodifiedSince: past, HasUnmodifiedSince: true}); !errors.Is(err, ErrPrecondition) {
		t.Fatalf("if-unmodified-since err = %v", err)
	}
	// If-Match passing makes If-Unmodified-Since moot: If-Unmodified-Since is
	// skipped entirely when If-Match is present.
	res, err := svc.Get(GetInput{
		Bucket: "photos", Key: "a.bin", IfMatch: []string{obj.ETag},
		IfUnmodifiedSince: past, HasUnmodifiedSince: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if _, err := svc.Get(GetInput{Bucket: "missing", Key: "a.bin"}); !errors.Is(err, store.ErrNoSuchBucket) {
		t.Fatalf("missing bucket err = %v", err)
	}
	if _, err := svc.Get(GetInput{Bucket: "photos", Key: "nope"}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("missing key err = %v", err)
	}
}

func TestCopyStoresNewBytes(t *testing.T) {
	svc, st := testService(t)
	if err := st.CreateBucket("photos"); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateBucket("album"); err != nil {
		t.Fatal(err)
	}
	if err := putBody(svc, "photos", "hello.txt", []byte("hello"), func(in *Input) {
		in.ContentType = "text/plain"
		in.UserMetadata = map[string]string{"Author": "ada"}
		in.Tags = map[string]string{"color": "blue"}
	}); err != nil {
		t.Fatal(err)
	}
	src, err := st.Object("photos", "hello.txt")
	if err != nil {
		t.Fatal(err)
	}

	out, err := svc.Copy(CopyInput{
		Bucket: "album", Key: "hello.txt", SourceBucket: "photos", SourceKey: "hello.txt",
		ContentType: "application/ignored",
	})
	if err != nil {
		t.Fatal(err)
	}
	if out.ETag != `"`+src.ETag+`"` {
		t.Fatalf("copy etag %s", out.ETag)
	}
	kept, err := st.Object("album", "hello.txt")
	if err != nil {
		t.Fatal(err)
	}
	if kept.ContentType != "text/plain" || kept.UserMetadata["Author"] != "ada" || kept.Tags["color"] != "blue" {
		t.Fatalf("copy kept request headers: %+v", kept)
	}
	if kept.File == src.File {
		t.Fatal("copy reused the source blob")
	}
	// Overwriting the destination must not touch what a reader of the
	// source sees.
	if err := putBody(svc, "album", "hello.txt", []byte("changed"), nil); err != nil {
		t.Fatal(err)
	}
	_, f, err := st.OpenObject("photos", "hello.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	got, err := readAllFile(f)
	if err != nil || string(got) != "hello" {
		t.Fatalf("source bytes after dest overwrite: %q err %v", got, err)
	}

	if _, err := svc.Copy(CopyInput{
		Bucket: "photos", Key: "hello.txt", SourceBucket: "photos", SourceKey: "hello.txt",
	}); !errors.Is(err, ErrSameObject) {
		t.Fatalf("self copy err = %v", err)
	}
	if _, err := svc.Copy(CopyInput{
		Bucket: "photos", Key: "x.txt", SourceBucket: "photos", SourceKey: "missing.txt",
	}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("missing source err = %v", err)
	}
}
