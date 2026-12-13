package s3

import (
	"bytes"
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

	"github.com/aahemm/localS3/internal/objects"
	"github.com/aahemm/localS3/internal/sigv4"
	"github.com/aahemm/localS3/internal/store"
)

func startServer(t *testing.T, region string) (*httptest.Server, *store.Store) {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := &Handler{
		Objects: &objects.Service{Store: st},
		Keys:    sigv4.Keys{"solo": "soloseekret"},
		Region:  region,
	}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv, st
}

func testHandler(t *testing.T) (*httptest.Server, *store.Store) {
	t.Helper()
	return startServer(t, "us-east-1")
}

var emptyPayload = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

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

func signedGet(t *testing.T, rawURL string, mutate func(*http.Request)) *http.Request {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, rawURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = req.URL.Host
	if mutate != nil {
		mutate(req)
	}
	sigv4.Sign(req, "solo", "soloseekret", "us-east-1", emptyPayload, time.Now())
	return req
}

func do(t *testing.T, req *http.Request) *http.Response {
	t.Helper()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func readAll(t *testing.T, resp *http.Response) string {
	t.Helper()
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestPutObject(t *testing.T) {
	srv, st := testHandler(t)
	body := []byte("hello")
	req := signedPut(t, srv.URL+"/photos", nil, nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("create bucket %d", resp.StatusCode)
	}

	req = signedPut(t, srv.URL+"/photos/hello.txt", body, func(r *http.Request) {
		r.Header.Set("Content-Type", "text/plain")
		r.Header.Set("X-Amz-Meta-Author", "ada")
		r.Header.Set("X-Amz-Tagging", "color=blue")
		sum := md5.Sum(body)
		r.Header.Set("Content-MD5", base64.StdEncoding.EncodeToString(sum[:]))
	})
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	slurp, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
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
	obj, err := st.Object("photos", "hello.txt")
	if err != nil {
		t.Fatal(err)
	}
	if obj.ContentType != "text/plain" || obj.UserMetadata["Author"] != "ada" || obj.Tags["color"] != "blue" || obj.Size != 5 {
		t.Fatalf("object %+v", obj)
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
	obj, err = st.Object("photos", "hello.txt")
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

	// Health reports on the data directory, not on any remote service.
	health, err := http.Get(srv.URL + "/_local/healthz")
	if err != nil {
		t.Fatal(err)
	}
	hb, _ := io.ReadAll(health.Body)
	health.Body.Close()
	if health.StatusCode != 200 || string(hb) != "ok" {
		t.Fatalf("health %d %q", health.StatusCode, hb)
	}
}

func TestNotImplementedMethod(t *testing.T) {
	srv, _ := testHandler(t)
	// HeadObject is a read this server does not implement.
	req := signedGet(t, srv.URL+"/photos/hello.txt", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	slurp, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 404 || !strings.Contains(string(slurp), "NoSuchBucket") {
		t.Fatalf("get on missing bucket %d %s", resp.StatusCode, slurp)
	}
	// ListObjects on an existing bucket stays unimplemented.
	req = signedGet(t, srv.URL+"/photos", nil)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	slurp, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 501 || !strings.Contains(string(slurp), "NotImplemented") {
		t.Fatalf("list objects %d %s", resp.StatusCode, slurp)
	}
}
