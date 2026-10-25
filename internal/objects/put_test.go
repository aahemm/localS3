package objects

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"testing"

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
