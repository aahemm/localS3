package objects

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/aahemm/SoloS3/internal/meta"
	"github.com/aahemm/SoloS3/internal/testutil"
	"github.com/aahemm/SoloS3/internal/weed"
)

func testService(t *testing.T, chunk int) (*Service, *weed.Fake, *meta.Store) {
	t.Helper()
	db, err := meta.Open(context.Background(), testutil.DSN(t, "solos3_objects"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	if err := db.Reset(context.Background()); err != nil {
		t.Fatal(err)
	}
	fake := weed.NewFake()
	t.Cleanup(fake.Close)
	svc := &Service{Meta: db, Weed: weed.New(fake.Master.URL, "000", false), ChunkSize: chunk}
	return svc, fake, db
}

func md5Sum(b []byte) []byte {
	sum := md5.Sum(b)
	return sum[:]
}

func TestPutChunksAndBadDigest(t *testing.T) {
	svc, fake, db := testService(t, 4)
	ctx := context.Background()
	if err := db.CreateBucket(ctx, "photos"); err != nil {
		t.Fatal(err)
	}
	body := []byte("0123456789")
	out, err := svc.Put(ctx, Input{
		Bucket: "photos", Key: "a.bin", Body: bytes.NewReader(body),
		ContentLength: int64(len(body)), HasLength: true,
		ContentType: "application/octet-stream", StorageClass: "STANDARD",
	})
	if err != nil {
		t.Fatal(err)
	}
	if out.ETag != `"`+hex.EncodeToString(md5Sum(body))+`"` {
		t.Fatalf("etag %s", out.ETag)
	}
	assigns, uploads, _ := fake.Counts()
	if assigns != 3 || uploads != 3 {
		t.Fatalf("assign=%d upload=%d", assigns, uploads)
	}
	obj, err := db.GetObject(ctx, "photos", "a.bin")
	if err != nil || obj.Size != 10 {
		t.Fatalf("object %+v err=%v", obj, err)
	}

	_, err = svc.Put(ctx, Input{
		Bucket: "photos", Key: "a.bin", Body: bytes.NewReader(body),
		ContentLength: int64(len(body)), HasLength: true,
		ContentType: "application/octet-stream", StorageClass: "STANDARD",
		ContentMD5: []byte("not-the-md5!!!!"),
	})
	if err != ErrBadDigest {
		t.Fatalf("err = %v", err)
	}
	obj, err = db.GetObject(ctx, "photos", "a.bin")
	if err != nil || obj.ETag != hex.EncodeToString(md5Sum(body)) {
		t.Fatalf("object changed: %+v err=%v", obj, err)
	}
}

func TestSweepKeepsPublishedNeedle(t *testing.T) {
	svc, fake, db := testService(t, 8)
	ctx := context.Background()
	if err := db.CreateBucket(ctx, "photos"); err != nil {
		t.Fatal(err)
	}
	body := []byte("hello")
	if _, err := svc.Put(ctx, Input{
		Bucket: "photos", Key: "a.bin", Body: bytes.NewReader(body),
		ContentLength: int64(len(body)), HasLength: true,
		ContentType: "application/octet-stream", StorageClass: "STANDARD",
	}); err != nil {
		t.Fatal(err)
	}
	chunks, err := db.Chunks(ctx, "photos", "a.bin")
	if err != nil || len(chunks) != 1 {
		t.Fatalf("chunks %+v err %v", chunks, err)
	}
	fid := chunks[0].Fid
	if err := db.RecordGarbage(ctx, []string{fid}); err != nil {
		t.Fatal(err)
	}
	if err := svc.Sweep(ctx, time.Nanosecond); err != nil {
		t.Fatal(err)
	}
	got, ok := fake.Blob(fid)
	if !ok || string(got) != "hello" {
		t.Fatalf("published needle %q found %v", got, ok)
	}
	left, err := db.Garbage(ctx, 10)
	if err != nil || len(left) != 0 {
		t.Fatalf("garbage %v err %v", left, err)
	}
}

func TestSweepThenCommitDoesNotPublish(t *testing.T) {
	svc, fake, db := testService(t, 8)
	ctx := context.Background()
	if err := db.CreateBucket(ctx, "photos"); err != nil {
		t.Fatal(err)
	}
	body := []byte("hello")
	assigned, err := svc.Weed.Assign(ctx, "photos", int64(len(body)))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.InsertPending(ctx, assigned.Fid); err != nil {
		t.Fatal(err)
	}
	if err := svc.Weed.Upload(ctx, assigned, body); err != nil {
		t.Fatal(err)
	}
	agePending(t, assigned.Fid)
	if err := svc.Sweep(ctx, time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, ok := fake.Blob(assigned.Fid); ok {
		t.Fatal("sweeper left the needle")
	}
	_, err = db.CommitPut(ctx, meta.Object{
		Bucket: "photos", Key: "late.bin", Size: int64(len(body)), ETag: "x",
		ContentType: "text/plain", StorageClass: "STANDARD",
	}, []meta.Chunk{{Index: 0, Fid: assigned.Fid, Offset: 0, Size: int64(len(body))}}, meta.Precondition{})
	if !errors.Is(err, meta.ErrPendingLost) {
		t.Fatalf("err = %v", err)
	}
	if _, err := db.GetObject(ctx, "photos", "late.bin"); !errors.Is(err, meta.ErrNotFound) {
		t.Fatalf("published swept needle: %v", err)
	}
}

func TestCommitBeforeSweepKeepsNeedle(t *testing.T) {
	svc, fake, db := testService(t, 8)
	ctx := context.Background()
	if err := db.CreateBucket(ctx, "photos"); err != nil {
		t.Fatal(err)
	}
	body := []byte("hello")
	assigned, err := svc.Weed.Assign(ctx, "photos", int64(len(body)))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.InsertPending(ctx, assigned.Fid); err != nil {
		t.Fatal(err)
	}
	if err := svc.Weed.Upload(ctx, assigned, body); err != nil {
		t.Fatal(err)
	}
	agePending(t, assigned.Fid)
	if _, err := db.CommitPut(ctx, meta.Object{
		Bucket: "photos", Key: "kept.bin", Size: int64(len(body)), ETag: "x",
		ContentType: "text/plain", StorageClass: "STANDARD",
	}, []meta.Chunk{{Index: 0, Fid: assigned.Fid, Offset: 0, Size: int64(len(body))}}, meta.Precondition{}); err != nil {
		t.Fatal(err)
	}
	if err := svc.Sweep(ctx, time.Nanosecond); err != nil {
		t.Fatal(err)
	}
	got, ok := fake.Blob(assigned.Fid)
	if !ok || string(got) != "hello" {
		t.Fatalf("committed needle %q found %v", got, ok)
	}
}

func agePending(t *testing.T, fid string) {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, testutil.DSN(t, "solos3_objects"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	tag, err := conn.Exec(ctx, `UPDATE pending_blobs SET created_at = now() - interval '48 hours' WHERE fid = $1`, fid)
	if err != nil {
		t.Fatal(err)
	}
	if tag.RowsAffected() != 1 {
		t.Fatalf("aged %d rows", tag.RowsAffected())
	}
}
