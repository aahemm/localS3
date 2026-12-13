package s3

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/aahemm/localS3/internal/store"
)

func TestCopyObjectHonorsHeaders(t *testing.T) {
	srv, st := startServer(t, "us-east-1")
	body := []byte("hello")

	for _, bucket := range []string{"photos", "album"} {
		req := signedPut(t, srv.URL+"/"+bucket, nil, nil)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("create %s %d", bucket, resp.StatusCode)
		}
	}

	req := signedPut(t, srv.URL+"/photos/hello.txt", body, func(r *http.Request) {
		r.Header.Set("Content-Type", "text/plain")
		r.Header.Set("X-Amz-Meta-Author", "ada")
		r.Header.Set("X-Amz-Tagging", "color=blue")
		r.Header.Set("Cache-Control", "max-age=60")
		r.Header.Set("X-Amz-Website-Redirect-Location", "/index.html")
	})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("put %d", resp.StatusCode)
	}
	etag := resp.Header.Get("ETag")
	src, err := st.Object("photos", "hello.txt")
	if err != nil {
		t.Fatal(err)
	}

	// Default directives are COPY. Request metadata, tags, and content type
	// must not replace the source.
	resp = do(t, signedPut(t, srv.URL+"/photos/kept.txt", nil, func(r *http.Request) {
		r.Header.Set("X-Amz-Copy-Source", "/photos/hello.txt")
		r.Header.Set("X-Amz-Copy-Source-If-Match", etag)
		r.Header.Set("X-Amz-Copy-Source-If-Modified-Since", time.Now().Add(-time.Hour).UTC().Format(http.TimeFormat))
		r.Header.Set("Content-Type", "application/ignored")
		r.Header.Set("X-Amz-Meta-Other", "no")
		r.Header.Set("X-Amz-Tagging", "color=red")
		r.Header.Set("Cache-Control", "no-cache")
		r.Header.Set("X-Amz-Website-Redirect-Location", "/other")
	}))
	slurp := readAll(t, resp)
	if resp.StatusCode != 200 || !strings.Contains(slurp, "CopyObjectResult") || resp.Header.Get("ETag") != etag {
		t.Fatalf("copy status %d etag %q body %s", resp.StatusCode, resp.Header.Get("ETag"), slurp)
	}
	kept, err := st.Object("photos", "kept.txt")
	if err != nil {
		t.Fatal(err)
	}
	if kept.ContentType != "text/plain" || kept.UserMetadata["Author"] != "ada" || kept.UserMetadata["Other"] != "" ||
		kept.Tags["color"] != "blue" || kept.CacheControl != "max-age=60" ||
		kept.WebsiteRedirect != "/index.html" || kept.ETag != src.ETag || kept.ChecksumSHA256 != src.ChecksumSHA256 {
		t.Fatalf("copied headers %+v", kept)
	}
	if kept.File == src.File {
		t.Fatal("copy reused the source blob")
	}
	// Overwriting the destination cannot change what a reader of the source
	// sees: the two keys do not share a file.
	resp = do(t, signedPut(t, srv.URL+"/photos/kept.txt", []byte("changed"), nil))
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("overwrite dest %d", resp.StatusCode)
	}
	resp = do(t, signedGet(t, srv.URL+"/photos/hello.txt", nil))
	if got := readAll(t, resp); resp.StatusCode != 200 || got != "hello" {
		t.Fatalf("source after dest overwrite %d %q", resp.StatusCode, got)
	}

	resp = do(t, signedPut(t, srv.URL+"/photos/replaced.txt", nil, func(r *http.Request) {
		r.Header.Set("X-Amz-Copy-Source", "/photos/hello.txt")
		r.Header.Set("X-Amz-Metadata-Directive", "REPLACE")
		r.Header.Set("Content-Type", "image/png")
		r.Header.Set("X-Amz-Meta-Title", "x")
		r.Header.Set("Cache-Control", "no-cache")
	}))
	if resp.StatusCode != 200 {
		t.Fatalf("replace metadata %d %s", resp.StatusCode, readAll(t, resp))
	}
	resp.Body.Close()
	replaced, err := st.Object("photos", "replaced.txt")
	if err != nil {
		t.Fatal(err)
	}
	if replaced.ContentType != "image/png" || replaced.UserMetadata["Title"] != "x" || replaced.UserMetadata["Author"] != "" ||
		replaced.CacheControl != "no-cache" || replaced.WebsiteRedirect != "" || replaced.Tags["color"] != "blue" {
		t.Fatalf("replaced metadata %+v", replaced)
	}

	resp = do(t, signedPut(t, srv.URL+"/photos/retagged.txt", nil, func(r *http.Request) {
		r.Header.Set("X-Amz-Copy-Source", "/photos/hello.txt")
		r.Header.Set("X-Amz-Tagging-Directive", "REPLACE")
		r.Header.Set("X-Amz-Tagging", "color=red")
		r.Header.Set("Content-Type", "application/ignored")
	}))
	if resp.StatusCode != 200 {
		t.Fatalf("replace tags %d %s", resp.StatusCode, readAll(t, resp))
	}
	resp.Body.Close()
	retagged, err := st.Object("photos", "retagged.txt")
	if err != nil {
		t.Fatal(err)
	}
	if retagged.Tags["color"] != "red" || retagged.ContentType != "text/plain" || retagged.UserMetadata["Author"] != "ada" {
		t.Fatalf("retagged %+v", retagged)
	}

	resp = do(t, signedPut(t, srv.URL+"/album/hello.txt", nil, func(r *http.Request) {
		r.Header.Set("X-Amz-Copy-Source", "/photos/hello.txt")
	}))
	if resp.StatusCode != 200 {
		t.Fatalf("cross bucket %d %s", resp.StatusCode, readAll(t, resp))
	}
	resp.Body.Close()
	resp = do(t, signedGet(t, srv.URL+"/album/hello.txt", nil))
	if got := readAll(t, resp); resp.StatusCode != 200 || got != "hello" {
		t.Fatalf("album read %d %q", resp.StatusCode, got)
	}

	resp = do(t, signedPut(t, srv.URL+"/photos/nope.txt", nil, func(r *http.Request) {
		r.Header.Set("X-Amz-Copy-Source", "/photos/hello.txt")
		r.Header.Set("X-Amz-Copy-Source-If-Match", `"00000000000000000000000000000000"`)
	}))
	slurp = readAll(t, resp)
	if resp.StatusCode != 412 || !strings.Contains(slurp, "PreconditionFailed") {
		t.Fatalf("bad source etag %d %s", resp.StatusCode, slurp)
	}
	if _, err := st.Object("photos", "nope.txt"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("failed precondition stored an object: %v", err)
	}

	resp = do(t, signedPut(t, srv.URL+"/photos/nope.txt", nil, func(r *http.Request) {
		r.Header.Set("X-Amz-Copy-Source", "/photos/hello.txt")
		r.Header.Set("X-Amz-Copy-Source-If-Unmodified-Since", time.Now().Add(-time.Hour).UTC().Format(http.TimeFormat))
	}))
	slurp = readAll(t, resp)
	if resp.StatusCode != 412 || !strings.Contains(slurp, "PreconditionFailed") {
		t.Fatalf("unmodified since %d %s", resp.StatusCode, slurp)
	}

	resp = do(t, signedPut(t, srv.URL+"/photos/missing.txt", nil, func(r *http.Request) {
		r.Header.Set("X-Amz-Copy-Source", "/photos/missing-source.txt")
	}))
	slurp = readAll(t, resp)
	if resp.StatusCode != 404 || !strings.Contains(slurp, "NoSuchKey") {
		t.Fatalf("missing source %d %s", resp.StatusCode, slurp)
	}

	resp = do(t, signedPut(t, srv.URL+"/photos/hello.txt", nil, func(r *http.Request) {
		r.Header.Set("X-Amz-Copy-Source", "/photos/hello.txt")
		r.Header.Set("Content-Type", "image/gif")
	}))
	slurp = readAll(t, resp)
	if resp.StatusCode != 400 || !strings.Contains(slurp, "InvalidRequest") {
		t.Fatalf("self copy %d %s", resp.StatusCode, slurp)
	}
	still, err := st.Object("photos", "hello.txt")
	if err != nil || still.ContentType != "text/plain" {
		t.Fatalf("self copy changed source %+v err %v", still, err)
	}

	resp = do(t, signedPut(t, srv.URL+"/photos/hello.txt", nil, func(r *http.Request) {
		r.Header.Set("X-Amz-Copy-Source", "/photos/hello.txt")
		r.Header.Set("X-Amz-Metadata-Directive", "REPLACE")
		r.Header.Set("Content-Type", "image/gif")
		r.Header.Set("X-Amz-Meta-Author", "ada")
	}))
	if resp.StatusCode != 200 {
		t.Fatalf("self replace %d %s", resp.StatusCode, readAll(t, resp))
	}
	resp.Body.Close()
	updated, err := st.Object("photos", "hello.txt")
	if err != nil || updated.ContentType != "image/gif" || updated.ETag != src.ETag || updated.UserMetadata["Author"] != "ada" {
		t.Fatalf("self replace %+v err %v", updated, err)
	}
	resp = do(t, signedGet(t, srv.URL+"/photos/hello.txt", nil))
	if got := readAll(t, resp); resp.StatusCode != 200 || got != "hello" {
		t.Fatalf("source bytes after self replace %d %q", resp.StatusCode, got)
	}

	// Copying into a missing bucket names that bucket in the error.
	resp = do(t, signedPut(t, srv.URL+"/nobucket/hello.txt", nil, func(r *http.Request) {
		r.Header.Set("X-Amz-Copy-Source", "/photos/hello.txt")
	}))
	slurp = readAll(t, resp)
	if resp.StatusCode != 404 || !strings.Contains(slurp, "NoSuchBucket") {
		t.Fatalf("missing dest bucket %d %s", resp.StatusCode, slurp)
	}
}
