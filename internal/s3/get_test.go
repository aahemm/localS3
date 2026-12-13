package s3

import (
	"crypto/md5"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/aahemm/localS3/internal/sigv4"
)

// putFixture creates a bucket, stores one object, and returns the object's
// quoted ETag for conditional tests.
func putFixture(t *testing.T, srvURL, bucket, key, body string) string {
	t.Helper()
	req := signedPut(t, srvURL+"/"+bucket, nil, nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("create bucket %d", resp.StatusCode)
	}
	req = signedPut(t, srvURL+"/"+bucket+"/"+key, []byte(body), func(r *http.Request) {
		r.Header.Set("Content-Type", "text/plain")
		r.Header.Set("X-Amz-Meta-Author", "ada")
		r.Header.Set("Cache-Control", "max-age=60")
		r.Header.Set("X-Amz-Website-Redirect-Location", "/index.html")
	})
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("put %d", resp.StatusCode)
	}
	return resp.Header.Get("ETag")
}

func TestGetObject(t *testing.T) {
	srv, _ := testHandler(t)
	etag := putFixture(t, srv.URL, "photos", "hello.txt", "hello")
	sum := md5.Sum([]byte("hello"))
	if etag != `"`+hex.EncodeToString(sum[:])+`"` {
		t.Fatalf("put etag %s", etag)
	}

	resp := do(t, signedGet(t, srv.URL+"/photos/hello.txt", nil))
	body := readAll(t, resp)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d body %s", resp.StatusCode, body)
	}
	if body != "hello" {
		t.Fatalf("body %q", body)
	}
	if resp.Header.Get("Content-Type") != "text/plain" {
		t.Fatalf("content type %q", resp.Header.Get("Content-Type"))
	}
	if resp.Header.Get("Content-Length") != "5" {
		t.Fatalf("content length %q", resp.Header.Get("Content-Length"))
	}
	if resp.Header.Get("ETag") != etag {
		t.Fatalf("etag %q", resp.Header.Get("ETag"))
	}
	if _, err := http.ParseTime(resp.Header.Get("Last-Modified")); err != nil {
		t.Fatalf("last modified %q: %v", resp.Header.Get("Last-Modified"), err)
	}
	if resp.Header.Get("Cache-Control") != "max-age=60" {
		t.Fatalf("cache control %q", resp.Header.Get("Cache-Control"))
	}
	if resp.Header.Get("X-Amz-Meta-Author") != "ada" {
		t.Fatalf("user meta %q", resp.Header.Get("X-Amz-Meta-Author"))
	}
	if resp.Header.Get("X-Amz-Website-Redirect-Location") != "/index.html" {
		t.Fatalf("redirect %q", resp.Header.Get("X-Amz-Website-Redirect-Location"))
	}
	if resp.Header.Get("x-amz-checksum-sha256") != "" {
		t.Fatal("checksum echoed without x-amz-checksum-mode")
	}

	// The checksum is stored on put with a signed payload and echoed on a
	// checksum-mode read.
	shaSum := sha256.Sum256([]byte("hello"))
	shaHeader := base64.StdEncoding.EncodeToString(shaSum[:])
	resp = do(t, signedPut(t, srv.URL+"/photos/sha.txt", []byte("hello"), func(r *http.Request) {
		r.Header.Set("X-Amz-Checksum-Sha256", shaHeader)
	}))
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("checksum put %d", resp.StatusCode)
	}
	resp = do(t, signedGet(t, srv.URL+"/photos/sha.txt", func(r *http.Request) {
		r.Header.Set("X-Amz-Checksum-Mode", "ENABLED")
	}))
	body = readAll(t, resp)
	if resp.StatusCode != 200 || body != "hello" {
		t.Fatalf("checksum get %d %q", resp.StatusCode, body)
	}
	if resp.Header.Get("x-amz-checksum-sha256") != shaHeader {
		t.Fatalf("checksum %q", resp.Header.Get("x-amz-checksum-sha256"))
	}
	if resp.Header.Get("x-amz-checksum-type") != "FULL_OBJECT" {
		t.Fatalf("checksum type %q", resp.Header.Get("x-amz-checksum-type"))
	}

	// Keys are addresses, not directories: a key containing slashes reads back.
	resp = do(t, signedPut(t, srv.URL+"/photos/nested/dir/file.txt", []byte("deep"), nil))
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("nested put %d", resp.StatusCode)
	}
	resp = do(t, signedGet(t, srv.URL+"/photos/nested/dir/file.txt", nil))
	if body := readAll(t, resp); resp.StatusCode != 200 || body != "deep" {
		t.Fatalf("nested get %d %q", resp.StatusCode, body)
	}
}

func TestGetObjectErrors(t *testing.T) {
	srv, _ := testHandler(t)
	putFixture(t, srv.URL, "photos", "hello.txt", "hello")

	resp := do(t, signedGet(t, srv.URL+"/photos/missing.txt", nil))
	body := readAll(t, resp)
	if resp.StatusCode != 404 || !strings.Contains(body, "NoSuchKey") {
		t.Fatalf("missing key %d %s", resp.StatusCode, body)
	}
	resp = do(t, signedGet(t, srv.URL+"/missing/hello.txt", nil))
	body = readAll(t, resp)
	if resp.StatusCode != 404 || !strings.Contains(body, "NoSuchBucket") {
		t.Fatalf("missing bucket %d %s", resp.StatusCode, body)
	}
	resp = do(t, signedGet(t, srv.URL+"/photos/hello.txt", func(r *http.Request) {
		r.Header.Set("Range", "bytes=0-1")
	}))
	body = readAll(t, resp)
	if resp.StatusCode != 501 || !strings.Contains(body, "NotImplemented") {
		t.Fatalf("range %d %s", resp.StatusCode, body)
	}
	resp = do(t, signedGet(t, srv.URL+"/photos/hello.txt", func(r *http.Request) {
		r.Header.Set("X-Amz-Checksum-Mode", "DISABLED")
	}))
	body = readAll(t, resp)
	if resp.StatusCode != 400 || !strings.Contains(body, "InvalidArgument") {
		t.Fatalf("checksum mode %d %s", resp.StatusCode, body)
	}
	resp = do(t, signedGet(t, srv.URL+"/photos/hello.txt?partNumber=1", nil))
	body = readAll(t, resp)
	if resp.StatusCode != 501 || !strings.Contains(body, "NotImplemented") {
		t.Fatalf("subresource %d %s", resp.StatusCode, body)
	}
	req, err := http.NewRequest(http.MethodGet, srv.URL+"/photos/hello.txt", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp = do(t, req)
	readAll(t, resp)
	if resp.StatusCode != 403 {
		t.Fatalf("unsigned get %d", resp.StatusCode)
	}
}

func TestGetObjectConditionals(t *testing.T) {
	srv, _ := testHandler(t)
	etag := putFixture(t, srv.URL, "photos", "hello.txt", "hello")
	resp := do(t, signedGet(t, srv.URL+"/photos/hello.txt", nil))
	lastModified := resp.Header.Get("Last-Modified")
	readAll(t, resp)
	before, err := http.ParseTime(lastModified)
	if err != nil {
		t.Fatal(err)
	}

	// If-None-Match on the current ETag answers 304 with no body.
	resp = do(t, signedGet(t, srv.URL+"/photos/hello.txt", func(r *http.Request) {
		r.Header.Set("If-None-Match", etag)
	}))
	body := readAll(t, resp)
	if resp.StatusCode != 304 || body != "" {
		t.Fatalf("if-none-match %d %q", resp.StatusCode, body)
	}
	if resp.Header.Get("ETag") != etag {
		t.Fatalf("304 etag %q", resp.Header.Get("ETag"))
	}
	// A list, and the `*` form, behave the same.
	resp = do(t, signedGet(t, srv.URL+"/photos/hello.txt", func(r *http.Request) {
		r.Header.Set("If-None-Match", `"00000000000000000000000000000000", `+etag)
	}))
	readAll(t, resp)
	if resp.StatusCode != 304 {
		t.Fatalf("if-none-match list %d", resp.StatusCode)
	}
	resp = do(t, signedGet(t, srv.URL+"/photos/hello.txt", func(r *http.Request) {
		r.Header.Set("If-None-Match", "*")
	}))
	readAll(t, resp)
	if resp.StatusCode != 304 {
		t.Fatalf("if-none-match star %d", resp.StatusCode)
	}
	// A non-matching ETag serves the object.
	resp = do(t, signedGet(t, srv.URL+"/photos/hello.txt", func(r *http.Request) {
		r.Header.Set("If-None-Match", `"00000000000000000000000000000000"`)
	}))
	if body := readAll(t, resp); resp.StatusCode != 200 || body != "hello" {
		t.Fatalf("if-none-match miss %d %q", resp.StatusCode, body)
	}

	// If-Modified-Since: not modified after Last-Modified -> 304.
	since := before.Add(time.Second).UTC().Format(http.TimeFormat)
	resp = do(t, signedGet(t, srv.URL+"/photos/hello.txt", func(r *http.Request) {
		r.Header.Set("If-Modified-Since", since)
	}))
	if body := readAll(t, resp); resp.StatusCode != 304 || body != "" {
		t.Fatalf("if-modified-since %d %q", resp.StatusCode, body)
	}
	// Modified since a time before the object -> 200.
	past := before.Add(-time.Hour).UTC().Format(http.TimeFormat)
	resp = do(t, signedGet(t, srv.URL+"/photos/hello.txt", func(r *http.Request) {
		r.Header.Set("If-Modified-Since", past)
	}))
	if body := readAll(t, resp); resp.StatusCode != 200 || body != "hello" {
		t.Fatalf("if-modified-since past %d %q", resp.StatusCode, body)
	}

	// If-Match: wrong ETag -> 412, right ETag -> 200.
	resp = do(t, signedGet(t, srv.URL+"/photos/hello.txt", func(r *http.Request) {
		r.Header.Set("If-Match", `"00000000000000000000000000000000"`)
	}))
	body = readAll(t, resp)
	if resp.StatusCode != 412 || !strings.Contains(body, "PreconditionFailed") {
		t.Fatalf("if-match %d %s", resp.StatusCode, body)
	}
	resp = do(t, signedGet(t, srv.URL+"/photos/hello.txt", func(r *http.Request) {
		r.Header.Set("If-Match", "*")
	}))
	if body := readAll(t, resp); resp.StatusCode != 200 || body != "hello" {
		t.Fatalf("if-match star %d %q", resp.StatusCode, body)
	}
	// A malformed conditional is rejected, not ignored.
	resp = do(t, signedGet(t, srv.URL+"/photos/hello.txt", func(r *http.Request) {
		r.Header.Set("If-Modified-Since", "not a date")
	}))
	body = readAll(t, resp)
	if resp.StatusCode != 400 || !strings.Contains(body, "InvalidArgument") {
		t.Fatalf("bad date %d %s", resp.StatusCode, body)
	}
	resp = do(t, signedGet(t, srv.URL+"/photos/hello.txt", func(r *http.Request) {
		r.Header.Set("If-Match", `W/`+etag)
	}))
	body = readAll(t, resp)
	if resp.StatusCode != 400 || !strings.Contains(body, "InvalidArgument") {
		t.Fatalf("weak if-match %d %s", resp.StatusCode, body)
	}
}

func TestGetObjectPresigned(t *testing.T) {
	srv, _ := testHandler(t)
	putFixture(t, srv.URL, "photos", "hello.txt", "hello")

	base, err := url.Parse(srv.URL + "/photos/hello.txt")
	if err != nil {
		t.Fatal(err)
	}
	if err := sigv4.Presign(&http.Request{Method: http.MethodGet, URL: base}, "solo", "soloseekret", "us-east-1", "", 3600, time.Now()); err != nil {
		t.Fatal(err)
	}
	// A plain fetch: no Authorization header on the client side.
	resp, err := http.Get(base.String())
	if err != nil {
		t.Fatal(err)
	}
	body := readAll(t, resp)
	if resp.StatusCode != 200 || body != "hello" {
		t.Fatalf("presigned get %d %q", resp.StatusCode, body)
	}

	// Tampering with the signed query invalidates it.
	tampered, err := url.Parse(base.String())
	if err != nil {
		t.Fatal(err)
	}
	q := tampered.Query()
	q.Set("X-Amz-Expires", "604801")
	tampered.RawQuery = q.Encode()
	resp, err = http.Get(tampered.String())
	if err != nil {
		t.Fatal(err)
	}
	body = readAll(t, resp)
	if resp.StatusCode != 403 || !strings.Contains(body, "SignatureDoesNotMatch") {
		t.Fatalf("tampered presign %d %s", resp.StatusCode, body)
	}
}
