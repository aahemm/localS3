package sigv4

import (
	"errors"
	"net/http"
	"testing"
	"time"
)

func TestVerifyPublishedVector(t *testing.T) {
	req, err := http.NewRequest(http.MethodPut, "http://s3.example.com/photos/hello.txt", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = "s3.example.com"
	req.Header.Set("X-Amz-Date", "20130524T000000Z")
	req.Header.Set("X-Amz-Content-Sha256", "UNSIGNED-PAYLOAD")
	req.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential=AKIAIOSFODNN7EXAMPLE/20130524/us-east-1/s3/aws4_request, SignedHeaders=host;x-amz-content-sha256;x-amz-date, Signature=f0bb36bb093033b7a14d3bd5cea04c82848f61a5c4c6c1bfb331182180f883b7")

	keys := Keys{"AKIAIOSFODNN7EXAMPLE": "wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY"}
	now := time.Date(2013, 5, 24, 0, 0, 0, 0, time.UTC)
	if err := Verify(req, keys, "us-east-1", now, 15*time.Minute); err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential=AKIAIOSFODNN7EXAMPLE/20130524/us-east-1/s3/aws4_request, SignedHeaders=host;x-amz-content-sha256;x-amz-date, Signature=0000000000000000000000000000000000000000000000000000000000000000")
	if err := Verify(req, keys, "us-east-1", now, 15*time.Minute); err != ErrSignature {
		t.Fatalf("err = %v", err)
	}
}

func TestSignRoundTrip(t *testing.T) {
	req, err := http.NewRequest(http.MethodPut, "http://127.0.0.1:9000/photos/a%20b.txt", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Amz-Meta-Author", "ada")
	now := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	Sign(req, "solo", "soloseekret", "us-east-1", "UNSIGNED-PAYLOAD", now)
	if err := Verify(req, Keys{"solo": "soloseekret"}, "us-east-1", now, time.Minute); err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Amz-Meta-Extra", "nope")
	if err := Verify(req, Keys{"solo": "soloseekret"}, "us-east-1", now, time.Minute); err != ErrUnsignedHeader {
		t.Fatalf("err = %v", err)
	}
}

func TestPresignSevenDays(t *testing.T) {
	keys := Keys{"solo": "soloseekret"}
	signedAt := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	skew := 15 * time.Minute
	newReq := func() *http.Request {
		t.Helper()
		r, err := http.NewRequest(http.MethodPut, "http://s3.example.com/photos/week.txt", nil)
		if err != nil {
			t.Fatal(err)
		}
		r.Host = "s3.example.com"
		return r
	}

	presigned := newReq()
	if err := Presign(presigned, "solo", "soloseekret", "us-east-1", "UNSIGNED-PAYLOAD", 604800, signedAt); err != nil {
		t.Fatal(err)
	}
	if got := presigned.URL.Query().Get("X-Amz-Expires"); got != "604800" {
		t.Fatalf("expires %q", got)
	}
	if err := Verify(presigned, keys, "us-east-1", signedAt.Add(6*24*time.Hour), skew); err != nil {
		t.Fatal(err)
	}
	if err := Verify(presigned, keys, "us-east-1", signedAt.Add(604800*time.Second), skew); err != nil {
		t.Fatalf("deadline: %v", err)
	}
	if err := Verify(presigned, keys, "us-east-1", signedAt.Add(604800*time.Second+time.Second), skew); !errors.Is(err, ErrSkew) {
		t.Fatalf("expired: %v", err)
	}
	if err := Verify(presigned, keys, "us-east-1", signedAt.Add(-15*time.Minute), skew); err != nil {
		t.Fatalf("future edge: %v", err)
	}
	if err := Verify(presigned, keys, "us-east-1", signedAt.Add(-16*time.Minute), skew); !errors.Is(err, ErrSkew) {
		t.Fatalf("future: %v", err)
	}

	if err := Presign(newReq(), "solo", "soloseekret", "us-east-1", "", 604801, signedAt); !errors.Is(err, ErrBadAuth) {
		t.Fatalf("presign cap: %v", err)
	}
	if err := Presign(newReq(), "solo", "soloseekret", "us-east-1", "UNSIGNED-PAYLOAD", 0, signedAt); !errors.Is(err, ErrBadAuth) {
		t.Fatalf("presign zero: %v", err)
	}

	for _, expires := range []string{"", "0", "604801", "99999999999999999999"} {
		bad := newReq()
		q := bad.URL.Query()
		q.Set("X-Amz-Algorithm", algorithm)
		q.Set("X-Amz-Credential", "solo/20261001/us-east-1/s3/aws4_request")
		q.Set("X-Amz-Date", "20261001T120000Z")
		q.Set("X-Amz-Expires", expires)
		q.Set("X-Amz-SignedHeaders", "host")
		q.Set("X-Amz-Content-Sha256", "UNSIGNED-PAYLOAD")
		q.Set("X-Amz-Signature", "deadbeef")
		bad.URL.RawQuery = q.Encode()
		if err := Verify(bad, keys, "us-east-1", signedAt, skew); !errors.Is(err, ErrBadAuth) {
			t.Fatalf("expires %q: %v", expires, err)
		}
	}

	header := newReq()
	Sign(header, "solo", "soloseekret", "us-east-1", "UNSIGNED-PAYLOAD", signedAt)
	if err := Verify(header, keys, "us-east-1", signedAt.Add(14*time.Minute), skew); err != nil {
		t.Fatal(err)
	}
	if err := Verify(header, keys, "us-east-1", signedAt.Add(16*time.Minute), skew); !errors.Is(err, ErrSkew) {
		t.Fatalf("header skew: %v", err)
	}
	if err := Verify(header, keys, "us-east-1", signedAt.Add(6*24*time.Hour), skew); !errors.Is(err, ErrSkew) {
		t.Fatalf("header week: %v", err)
	}
}
