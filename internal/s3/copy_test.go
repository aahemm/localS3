package s3

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestCopyObjectHonorsHeaders(t *testing.T) {
	const dbName = "solos3_copy"
	srv, fake, db := startServer(t, dbName, "us-east-1")
	ctx := context.Background()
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
	req = signedPut(t, srv.URL+"/album", nil, nil)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("create album %d", resp.StatusCode)
	}

	req = signedPut(t, srv.URL+"/photos/hello.txt", body, func(r *http.Request) {
		r.Header.Set("Content-Type", "text/plain")
		r.Header.Set("X-Amz-Meta-Author", "ada")
		r.Header.Set("X-Amz-Tagging", "color=blue")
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
	etag := resp.Header.Get("ETag")
	src, err := db.GetObject(ctx, "photos", "hello.txt")
	if err != nil {
		t.Fatal(err)
	}

	// Default directives are COPY. Request metadata, tags, and content type must not replace the source.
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
	kept, err := db.GetObject(ctx, "photos", "kept.txt")
	if err != nil {
		t.Fatal(err)
	}
	if kept.ContentType != "text/plain" || kept.UserMetadata["Author"] != "ada" || kept.UserMetadata["Other"] != "" || kept.Tags["color"] != "blue" || kept.CacheControl != "max-age=60" || kept.WebsiteRedirect != "/index.html" || kept.ETag != src.ETag || kept.ChecksumSHA256 != src.ChecksumSHA256 {
		t.Fatalf("copied headers %+v", kept)
	}
	srcFid := chunkFid(t, dbName, "photos", "hello.txt")
	keptFid := chunkFid(t, dbName, "photos", "kept.txt")
	if srcFid == keptFid {
		t.Fatal("copy reused the source needle")
	}
	got, ok := fake.Blob(srcFid)
	if !ok || string(got) != "hello" {
		t.Fatalf("source needle %q", got)
	}
	got, ok = fake.Blob(keptFid)
	if !ok || string(got) != "hello" {
		t.Fatalf("dest needle %q", got)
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
	replaced, err := db.GetObject(ctx, "photos", "replaced.txt")
	if err != nil {
		t.Fatal(err)
	}
	if replaced.ContentType != "image/png" || replaced.UserMetadata["Title"] != "x" || replaced.UserMetadata["Author"] != "" || replaced.CacheControl != "no-cache" || replaced.WebsiteRedirect != "" || replaced.Tags["color"] != "blue" {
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
	retagged, err := db.GetObject(ctx, "photos", "retagged.txt")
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
	albumFid := chunkFid(t, dbName, "album", "hello.txt")
	got, ok = fake.Blob(albumFid)
	if !ok || string(got) != "hello" || albumFid == srcFid {
		t.Fatalf("album needle %s %q", albumFid, got)
	}

	resp = do(t, signedPut(t, srv.URL+"/photos/nope.txt", nil, func(r *http.Request) {
		r.Header.Set("X-Amz-Copy-Source", "/photos/hello.txt")
		r.Header.Set("X-Amz-Copy-Source-If-Match", `"00000000000000000000000000000000"`)
	}))
	slurp = readAll(t, resp)
	if resp.StatusCode != 412 || !strings.Contains(slurp, "PreconditionFailed") {
		t.Fatalf("bad source etag %d %s", resp.StatusCode, slurp)
	}
	if _, err := db.GetObject(ctx, "photos", "nope.txt"); err == nil {
		t.Fatal("failed precondition stored an object")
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
	still, err := db.GetObject(ctx, "photos", "hello.txt")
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
	updated, err := db.GetObject(ctx, "photos", "hello.txt")
	if err != nil || updated.ContentType != "image/gif" || updated.ETag != src.ETag || updated.UserMetadata["Author"] != "ada" {
		t.Fatalf("self replace %+v err %v", updated, err)
	}
	updatedFid := chunkFid(t, dbName, "photos", "hello.txt")
	got, ok = fake.Blob(updatedFid)
	if !ok || string(got) != "hello" || updatedFid == srcFid {
		t.Fatalf("self replace needle %s %q", updatedFid, got)
	}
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
