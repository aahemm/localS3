package s3

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"regexp"
	"strings"

	"github.com/aahemm/SoloS3/internal/meta"
	"github.com/aahemm/SoloS3/internal/sigv4"
)

// bucketName matches general-purpose bucket rules: 3–63 characters of
// lowercase letters, digits, dots, and hyphens, starting and ending with a
// letter or digit.
var bucketName = regexp.MustCompile(`^[a-z0-9][a-z0-9.\-]{1,61}[a-z0-9]$`)

func (h *Handler) createBucket(w http.ResponseWriter, r *http.Request, bucket, requestID string) {
	resource := "/" + bucket
	if err := h.authorize(r); err != nil {
		writeError(w, requestID, resource, err)
		return
	}
	if err := validateNewBucket(r, bucket, h.Region); err != nil {
		writeError(w, requestID, resource, err)
		return
	}
	if err := h.Objects.Meta.CreateBucket(r.Context(), bucket); err != nil {
		if errors.Is(err, meta.ErrBucketExists) {
			writeError(w, requestID, resource, fail(http.StatusConflict, "BucketAlreadyOwnedByYou", "Your previous request to create the named bucket succeeded and you already own it."))
			return
		}
		slog.Error("create bucket", "err", err, "request_id", requestID, "resource", resource)
		writeError(w, requestID, resource, fail(http.StatusInternalServerError, "InternalError", "We encountered an internal error. Please try again."))
		return
	}
	w.Header().Set("Location", "/"+bucket)
	w.Header().Set("Content-Length", "0")
	w.WriteHeader(http.StatusOK)
}

func validateNewBucket(r *http.Request, bucket, region string) *apiError {
	if !validBucketName(bucket) {
		return fail(http.StatusBadRequest, "InvalidBucketName", "The specified bucket is not valid.")
	}
	if err := rejectExtraQuery(r, "CreateBucket subresources are not implemented."); err != nil {
		return err
	}
	if err := rejectCreateHeaders(r); err != nil {
		return err
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		return fail(http.StatusBadRequest, "InvalidArgument", "The CreateBucketConfiguration is not valid.")
	}
	if err := checkDeclaredSHA256(r, body); err != nil {
		return err
	}
	constraint, apiErr := locationConstraint(body)
	if apiErr != nil {
		return apiErr
	}
	if constraint == "" {
		return nil
	}
	if region == "us-east-1" || constraint != region {
		return fail(http.StatusBadRequest, "InvalidLocationConstraint", "The specified location-constraint is not valid.")
	}
	return nil
}

func validBucketName(name string) bool {
	if !bucketName.MatchString(name) || strings.Contains(name, "..") {
		return false
	}
	return net.ParseIP(name) == nil
}

func rejectCreateHeaders(r *http.Request) *apiError {
	for name := range r.Header {
		lower := strings.ToLower(name)
		switch {
		case strings.HasPrefix(lower, "x-amz-grant-"):
			return fail(http.StatusBadRequest, "InvalidArgument", "CreateBucket grant headers are not supported.")
		case lower == "x-amz-bucket-object-lock-enabled" && strings.EqualFold(r.Header.Get(name), "true"):
			return fail(http.StatusNotImplemented, "NotImplemented", "Object Lock is not implemented.")
		}
	}
	switch strings.ToLower(r.Header.Get("X-Amz-Acl")) {
	case "", "private", "bucket-owner-full-control":
	default:
		return fail(http.StatusBadRequest, "InvalidArgument", "The specified canned ACL is not supported.")
	}
	switch r.Header.Get("X-Amz-Object-Ownership") {
	case "", "BucketOwnerEnforced":
	default:
		return fail(http.StatusBadRequest, "InvalidArgument", "The specified object ownership is not supported.")
	}
	return nil
}

func checkDeclaredSHA256(r *http.Request, body []byte) *apiError {
	payload := sigv4.PayloadHash(r)
	if payload == "" || payload == "UNSIGNED-PAYLOAD" || strings.HasPrefix(payload, "STREAMING-") {
		return nil
	}
	sum, err := hex.DecodeString(payload)
	if err != nil || len(sum) != sha256.Size {
		return fail(http.StatusBadRequest, "InvalidArgument", "x-amz-content-sha256 must be UNSIGNED-PAYLOAD or the hex SHA256 of the body.")
	}
	got := sha256.Sum256(body)
	if !bytesEqual(sum, got[:]) {
		return fail(http.StatusBadRequest, "XAmzContentSHA256Mismatch", "The provided x-amz-content-sha256 header does not match what was computed.")
	}
	return nil
}

func bytesEqual(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	var diff byte
	for i := range a {
		diff |= a[i] ^ b[i]
	}
	return diff == 0
}

func locationConstraint(body []byte) (string, *apiError) {
	trimmed := strings.TrimSpace(string(body))
	if trimmed == "" {
		return "", nil
	}
	var cfg struct {
		LocationConstraint string `xml:"LocationConstraint"`
	}
	if err := xml.Unmarshal([]byte(trimmed), &cfg); err != nil {
		return "", fail(http.StatusBadRequest, "MalformedXML", "The XML you provided was not well-formed or did not validate against our published schema.")
	}
	return strings.TrimSpace(cfg.LocationConstraint), nil
}
