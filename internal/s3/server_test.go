package s3

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/aahemm/SoloS3/internal/meta"
	"github.com/aahemm/SoloS3/internal/objects"
	"github.com/aahemm/SoloS3/internal/sigv4"
	"github.com/aahemm/SoloS3/internal/testutil"
	"github.com/aahemm/SoloS3/internal/weed"
)

func testHandler(t *testing.T) (*httptest.Server, *weed.Fake, *meta.Store) {
	t.Helper()
	return startServer(t, "solos3_http", "us-east-1")
}

func startServer(t *testing.T, dbName, region string) (*httptest.Server, *weed.Fake, *meta.Store) {
	t.Helper()
	db, err := meta.Open(context.Background(), testutil.DSN(t, dbName))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	if err := db.Reset(context.Background()); err != nil {
		t.Fatal(err)
	}
	fake := weed.NewFake()
	t.Cleanup(fake.Close)
	h := &Handler{
		Objects: &objects.Service{Meta: db, Weed: weed.New(fake.Master.URL, "000", false), ChunkSize: 8},
		Keys:    sigv4.Keys{"solo": "soloseekret"},
		Region:  region,
	}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv, fake, db
}

func signedPut(t *testing.T, rawURL string, body []byte, mutate func(*http.Request)) *http.Request {
	t.Helper()
	req, err := http.NewRequest(http.MethodPut, rawURL, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Host = req.URL.Host
	req.ContentLength = int64(len(body))
	if mutate != nil {
		mutate(req)
	}
	sum := sha256.Sum256(body)
	sigv4.Sign(req, "solo", "soloseekret", "us-east-1", hex.EncodeToString(sum[:]), time.Now())
	return req
}

func TestPutObject(t *testing.T) {
	srv, fake, db := testHandler(t)
	ctx := context.Background()
	if err := db.CreateBucket(ctx, "photos"); err != nil {
		t.Fatal(err)
	}
	body := []byte("hello")
	req := signedPut(t, srv.URL+"/photos/hello.txt", body, func(r *http.Request) {
		r.Header.Set("Content-Type", "text/plain")
		r.Header.Set("X-Amz-Meta-Author", "ada")
		r.Header.Set("X-Amz-Tagging", "color=blue")
		sum := md5.Sum(body)
		r.Header.Set("Content-MD5", base64.StdEncoding.EncodeToString(sum[:]))
	})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	slurp, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d body %s", resp.StatusCode, slurp)
	}
	wantETag := `"5d41402abc4b2a76b9719d911017c592"`
	if resp.Header.Get("ETag") != wantETag {
		t.Fatalf("etag %q", resp.Header.Get("ETag"))
	}
	if resp.Header.Get("x-amz-request-id") == "" {
		t.Fatal("missing request id")
	}
	obj, err := db.GetObject(ctx, "photos", "hello.txt")
	if err != nil {
		t.Fatal(err)
	}
	if obj.ContentType != "text/plain" || obj.UserMetadata["Author"] != "ada" || obj.Tags["color"] != "blue" || obj.Size != 5 {
		t.Fatalf("object %+v", obj)
	}
	assigns, _, _ := fake.Counts()
	if assigns != 1 {
		t.Fatalf("assigns %d", assigns)
	}

	// Overwrite, then a bad MD5 must leave the new bytes out and the old ETag in place.
	next := []byte("hello!")
	req = signedPut(t, srv.URL+"/photos/hello.txt", next, nil)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("overwrite status %d", resp.StatusCode)
	}
	bad := signedPut(t, srv.URL+"/photos/hello.txt", []byte("nope"), func(r *http.Request) {
		r.Header.Set("Content-MD5", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1}, md5.Size)))
	})
	resp, err = http.DefaultClient.Do(bad)
	if err != nil {
		t.Fatal(err)
	}
	slurp, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 400 || !strings.Contains(string(slurp), "BadDigest") {
		t.Fatalf("bad digest status %d body %s", resp.StatusCode, slurp)
	}
	obj, err = db.GetObject(ctx, "photos", "hello.txt")
	want := md5.Sum(next)
	if err != nil || obj.ETag != hex.EncodeToString(want[:]) {
		t.Fatalf("etag after bad digest %+v err=%v", obj, err)
	}

	// Create-if-absent.
	req = signedPut(t, srv.URL+"/photos/hello.txt", body, func(r *http.Request) {
		r.Header.Set("If-None-Match", "*")
	})
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	slurp, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 412 || !strings.Contains(string(slurp), "PreconditionFailed") {
		t.Fatalf("precondition status %d body %s", resp.StatusCode, slurp)
	}

	empty := signedPut(t, srv.URL+"/photos/empty", nil, nil)
	resp, err = http.DefaultClient.Do(empty)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 || resp.Header.Get("ETag") != `"d41d8cd98f00b204e9800998ecf8427e"` {
		t.Fatalf("empty status %d etag %s", resp.StatusCode, resp.Header.Get("ETag"))
	}

	missing := signedPut(t, srv.URL+"/missing/a", body, nil)
	resp, err = http.DefaultClient.Do(missing)
	if err != nil {
		t.Fatal(err)
	}
	slurp, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 404 || !strings.Contains(string(slurp), "NoSuchBucket") {
		t.Fatalf("missing bucket status %d body %s", resp.StatusCode, slurp)
	}

	acl := signedPut(t, srv.URL+"/photos/hello.txt", body, func(r *http.Request) {
		r.Header.Set("X-Amz-Acl", "public-read")
	})
	resp, err = http.DefaultClient.Do(acl)
	if err != nil {
		t.Fatal(err)
	}
	slurp, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 400 || !strings.Contains(string(slurp), "AccessControlListNotSupported") {
		t.Fatalf("acl status %d body %s", resp.StatusCode, slurp)
	}

	stream, err := http.NewRequest(http.MethodPut, srv.URL+"/photos/hello.txt", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	stream.Host = stream.URL.Host
	stream.ContentLength = int64(len(body))
	sigv4.Sign(stream, "solo", "soloseekret", "us-east-1", "STREAMING-AWS4-HMAC-SHA256-PAYLOAD", time.Now())
	resp, err = http.DefaultClient.Do(stream)
	if err != nil {
		t.Fatal(err)
	}
	slurp, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 501 || !strings.Contains(string(slurp), "aws-chunked") {
		t.Fatalf("stream status %d body %s", resp.StatusCode, slurp)
	}

	unsigned, err := http.NewRequest(http.MethodPut, srv.URL+"/photos/hello.txt", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp, err = http.DefaultClient.Do(unsigned)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatalf("unsigned status %d", resp.StatusCode)
	}
}
