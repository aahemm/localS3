package s3

import (
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/aahemm/localS3/internal/objects"
	"github.com/aahemm/localS3/internal/store"
)

func (h *Handler) getObject(w http.ResponseWriter, r *http.Request, bucket, key, requestID string) {
	resource := "/" + bucket + "/" + key
	if err := h.authorize(r); err != nil {
		writeError(w, requestID, resource, err)
		return
	}
	in, err := h.parseGet(r, bucket, key)
	if err != nil {
		writeError(w, requestID, resource, err)
		return
	}
	result, getErr := h.Objects.Get(in)
	if getErr != nil {
		// 304 Not Modified is a success with no body, not an XML error.
		if errors.Is(getErr, objects.ErrNotModified) {
			obj := result.Object
			w.Header().Set("ETag", `"`+obj.ETag+`"`)
			w.Header().Set("Last-Modified", obj.UpdatedAt.UTC().Format(http.TimeFormat))
			w.WriteHeader(http.StatusNotModified)
			return
		}
		mapped := mapGetError(getErr)
		if mapped.Status >= 500 {
			slog.Error("get object", "err", getErr, "request_id", requestID, "resource", resource)
		}
		writeError(w, requestID, resource, mapped)
		return
	}
	defer result.Body.Close()
	obj := result.Object

	w.Header().Set("Content-Type", obj.ContentType)
	w.Header().Set("ETag", `"`+obj.ETag+`"`)
	w.Header().Set("Last-Modified", obj.UpdatedAt.UTC().Format(http.TimeFormat))
	if obj.ContentDisposition != "" {
		w.Header().Set("Content-Disposition", obj.ContentDisposition)
	}
	if obj.ContentEncoding != "" {
		w.Header().Set("Content-Encoding", obj.ContentEncoding)
	}
	if obj.ContentLanguage != "" {
		w.Header().Set("Content-Language", obj.ContentLanguage)
	}
	if obj.CacheControl != "" {
		w.Header().Set("Cache-Control", obj.CacheControl)
	}
	if obj.Expires != "" {
		w.Header().Set("Expires", obj.Expires)
	}
	if obj.WebsiteRedirect != "" {
		w.Header().Set("x-amz-website-redirect-location", obj.WebsiteRedirect)
	}
	for name, val := range obj.UserMetadata {
		w.Header().Set("X-Amz-Meta-"+name, val)
	}
	if in.ChecksumMode && obj.ChecksumSHA256 != "" {
		w.Header().Set("x-amz-checksum-sha256", obj.ChecksumSHA256)
		w.Header().Set("x-amz-checksum-type", "FULL_OBJECT")
	}
	w.Header().Set("Content-Length", strconv.FormatInt(obj.Size, 10))
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, result.Body)
}

func (h *Handler) parseGet(r *http.Request, bucket, key string) (objects.GetInput, *apiError) {
	if strings.ContainsRune(key, 0) {
		return objects.GetInput{}, fail(http.StatusBadRequest, "InvalidArgument", "The object key contains a null byte.")
	}
	if len(key) > 1024 {
		return objects.GetInput{}, fail(http.StatusBadRequest, "KeyTooLongError", "Your key is too long.")
	}
	if err := rejectExtraQuery(r, "GetObject subresources are not implemented."); err != nil {
		return objects.GetInput{}, err
	}
	if r.Header.Get("Range") != "" {
		return objects.GetInput{}, fail(http.StatusNotImplemented, "NotImplemented", "Range reads are not implemented. Request the whole object.")
	}
	checksumMode := false
	if v := r.Header.Get("X-Amz-Checksum-Mode"); v != "" {
		if !strings.EqualFold(v, "ENABLED") {
			return objects.GetInput{}, fail(http.StatusBadRequest, "InvalidArgument", "x-amz-checksum-mode must be ENABLED.")
		}
		checksumMode = true
	}
	if h.OwnerID != "" {
		if got := r.Header.Get("X-Amz-Expected-Bucket-Owner"); got != "" && got != h.OwnerID {
			return objects.GetInput{}, fail(http.StatusForbidden, "AccessDenied", "The bucket owner does not match the expected owner.")
		}
	}
	if payer := r.Header.Get("X-Amz-Request-Payer"); payer != "" && !strings.EqualFold(payer, "requester") {
		return objects.GetInput{}, fail(http.StatusBadRequest, "InvalidArgument", "x-amz-request-payer must be requester.")
	}
	ifMatch, err := matchList(r.Header.Get("If-Match"), "If-Match")
	if err != nil {
		return objects.GetInput{}, err
	}
	ifNoneMatch, err := matchList(r.Header.Get("If-None-Match"), "If-None-Match")
	if err != nil {
		return objects.GetInput{}, err
	}
	in := objects.GetInput{
		Bucket:       bucket,
		Key:          key,
		IfMatch:      ifMatch,
		IfNoneMatch:  ifNoneMatch,
		ChecksumMode: checksumMode,
	}
	if raw := r.Header.Get("If-Modified-Since"); raw != "" {
		t, parseErr := http.ParseTime(raw)
		if parseErr != nil {
			return objects.GetInput{}, fail(http.StatusBadRequest, "InvalidArgument", "If-Modified-Since is not a valid HTTP date.")
		}
		in.IfModifiedSince = t
		in.HasModifiedSince = true
	}
	if raw := r.Header.Get("If-Unmodified-Since"); raw != "" {
		t, parseErr := http.ParseTime(raw)
		if parseErr != nil {
			return objects.GetInput{}, fail(http.StatusBadRequest, "InvalidArgument", "If-Unmodified-Since is not a valid HTTP date.")
		}
		in.IfUnmodifiedSince = t
		in.HasUnmodifiedSince = true
	}
	return in, nil
}

// matchList parses an If-Match or If-None-Match header. If-Match takes a
// single ETag or `*`, like PutObject's If-Match; If-None-Match may be a
// comma-separated list, because that is what a plain HTTP client sends after
// it saw an ETag. Weak validators are rejected: this server's ETags are
// strong MD5s and never match weakly.
func matchList(raw, name string) ([]string, *apiError) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	parts := strings.Split(raw, ",")
	if name == "If-Match" && len(parts) > 1 {
		return nil, fail(http.StatusBadRequest, "InvalidArgument", "If-Match must be a single ETag.")
	}
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			return nil, fail(http.StatusBadRequest, "InvalidArgument", name+" is not a valid ETag list.")
		}
		if strings.HasPrefix(part, "W/") {
			return nil, fail(http.StatusBadRequest, "InvalidArgument", name+" must not use weak ETags.")
		}
		if part != "*" {
			part = strings.TrimPrefix(part, `"`)
			part = strings.TrimSuffix(part, `"`)
			if part == "" {
				return nil, fail(http.StatusBadRequest, "InvalidArgument", name+" is not a valid ETag list.")
			}
		}
		out = append(out, part)
	}
	return out, nil
}

func mapGetError(err error) *apiError {
	switch {
	case errors.Is(err, store.ErrNoSuchBucket):
		return fail(http.StatusNotFound, "NoSuchBucket", "The specified bucket does not exist.")
	case errors.Is(err, store.ErrNotFound):
		return fail(http.StatusNotFound, "NoSuchKey", "The specified key does not exist.")
	case errors.Is(err, objects.ErrPrecondition):
		return fail(http.StatusPreconditionFailed, "PreconditionFailed", "At least one of the pre-conditions you specified did not hold.")
	default:
		return fail(http.StatusInternalServerError, "InternalError", "We encountered an internal error. Please try again.")
	}
}
