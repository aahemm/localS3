package s3

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/aahemm/localS3/internal/objects"
	"github.com/aahemm/localS3/internal/sigv4"
)

// Handler serves path-style S3. CreateBucket, PutObject, CopyObject, and
// GetObject are implemented.
type Handler struct {
	Objects *objects.Service
	Keys    sigv4.Keys
	Region  string
	OwnerID string
	Now     func() time.Time
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	requestID := newRequestID()
	w.Header().Set("Server", "LocalS3")
	w.Header().Set("x-amz-request-id", requestID)
	w.Header().Set("x-amz-id-2", requestID)

	if r.URL.Path == "/_local/healthz" {
		h.health(w, r)
		return
	}

	bucket, key := splitPath(r.URL.Path)
	resource := r.URL.Path
	if bucket == "" {
		writeError(w, requestID, resource, fail(http.StatusNotFound, "NoSuchBucket", "The specified bucket does not exist."))
		return
	}
	switch {
	case r.Method == http.MethodPut && key == "":
		h.createBucket(w, r, bucket, requestID)
	case r.Method == http.MethodPut:
		h.putObject(w, r, bucket, key, requestID)
	case r.Method == http.MethodGet && key != "":
		h.getObject(w, r, bucket, key, requestID)
	default:
		writeError(w, requestID, resource, fail(http.StatusNotImplemented, "NotImplemented", "This server currently implements CreateBucket, PutObject, CopyObject, and GetObject."))
	}
}

func (h *Handler) health(w http.ResponseWriter, r *http.Request) {
	if err := h.Objects.Store.Ping(); err != nil {
		http.Error(w, "storage", http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("ok"))
}

func (h *Handler) now() time.Time {
	if h.Now != nil {
		return h.Now()
	}
	return time.Now()
}

func (h *Handler) authorize(r *http.Request) *apiError {
	err := sigv4.Verify(r, h.Keys, h.Region, h.now(), 15*time.Minute)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, sigv4.ErrMissingAuth):
		return fail(http.StatusForbidden, "AccessDenied", "Access Denied.")
	case errors.Is(err, sigv4.ErrInvalidAccessKey):
		return fail(http.StatusForbidden, "InvalidAccessKeyId", "The access key id you provided does not exist in our records.")
	case errors.Is(err, sigv4.ErrSignature), errors.Is(err, sigv4.ErrUnsignedHeader), errors.Is(err, sigv4.ErrBadAuth), errors.Is(err, sigv4.ErrRegion):
		return fail(http.StatusForbidden, "SignatureDoesNotMatch", "The request signature we calculated does not match the signature you provided.")
	case errors.Is(err, sigv4.ErrSkew), errors.Is(err, sigv4.ErrBadDate):
		return fail(http.StatusForbidden, "RequestTimeTooSkewed", "The difference between the request time and the server's time is too large.")
	default:
		slog.Error("authorize", "err", err)
		return fail(http.StatusForbidden, "SignatureDoesNotMatch", "The request signature we calculated does not match the signature you provided.")
	}
}

func splitPath(path string) (bucket, key string) {
	path = strings.TrimPrefix(path, "/")
	if path == "" {
		return "", ""
	}
	bucket, key, _ = strings.Cut(path, "/")
	return bucket, key
}

func newRequestID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "0000000000000000"
	}
	return hex.EncodeToString(b[:])
}
