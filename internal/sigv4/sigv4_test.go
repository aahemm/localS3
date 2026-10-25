package sigv4

import (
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
