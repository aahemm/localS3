package meta

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aahemm/SoloS3/internal/testutil"
)

func testStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(context.Background(), testutil.DSN(t, "solos3_meta"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	if err := s.Reset(context.Background()); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestCommitPutOverwriteAndPreconditions(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	if err := s.CreateBucket(ctx, "photos"); err != nil {
		t.Fatal(err)
	}
	ok, err := s.BucketExists(ctx, "photos")
	if err != nil || !ok {
		t.Fatalf("bucket exists = %v err=%v", ok, err)
	}

	old, err := s.CommitPut(ctx, sample("photos", "a.jpg", "etag1", 3), []Chunk{{Index: 0, Fid: "3,aaa", Offset: 0, Size: 3}}, Precondition{})
	if err != nil {
		t.Fatal(err)
	}
	if len(old) != 0 {
		t.Fatalf("first put garbage = %v", old)
	}
	got, err := s.GetObject(ctx, "photos", "a.jpg")
	if err != nil {
		t.Fatal(err)
	}
	if got.ETag != "etag1" || got.UserMetadata["author"] != "ada" || got.Tags["color"] != "blue" {
		t.Fatalf("object = %+v", got)
	}

	if err := s.InsertPending(ctx, "3,bbb"); err != nil {
		t.Fatal(err)
	}
	garbage, err := s.CommitPut(ctx, sample("photos", "a.jpg", "etag2", 4), []Chunk{{Index: 0, Fid: "3,bbb", Offset: 0, Size: 4}}, Precondition{})
	if err != nil {
		t.Fatal(err)
	}
	if len(garbage) != 1 || garbage[0] != "3,aaa" {
		t.Fatalf("garbage = %v", garbage)
	}
	pending, err := s.ExpiredPending(ctx, time.Now().Add(time.Hour), 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 0 {
		t.Fatalf("pending still present: %v", pending)
	}
	listed, err := s.Garbage(ctx, 10)
	if err != nil || len(listed) != 1 || listed[0] != "3,aaa" {
		t.Fatalf("garbage table = %v err=%v", listed, err)
	}

	_, err = s.CommitPut(ctx, sample("photos", "a.jpg", "etag3", 1), nil, Precondition{IfNoneMatch: true})
	if !errors.Is(err, ErrCondition) {
		t.Fatalf("if-none-match err = %v", err)
	}
	_, err = s.CommitPut(ctx, sample("photos", "a.jpg", "etag3", 1), nil, Precondition{IfMatch: "nope"})
	if !errors.Is(err, ErrCondition) {
		t.Fatalf("if-match err = %v", err)
	}
	_, err = s.CommitPut(ctx, sample("missing", "a.jpg", "etag3", 1), nil, Precondition{})
	if !errors.Is(err, ErrNoSuchBucket) {
		t.Fatalf("missing bucket err = %v", err)
	}
}

func sample(bucket, key, etag string, size int64) Object {
	return Object{
		Bucket: bucket, Key: key, Size: size, ETag: etag,
		ContentType: "image/jpeg", StorageClass: "STANDARD",
		UserMetadata: map[string]string{"author": "ada"},
		Tags:         map[string]string{"color": "blue"},
	}
}
