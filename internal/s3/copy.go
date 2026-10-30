package s3

import (
	"crypto/md5"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/aahemm/SoloS3/internal/meta"
	"github.com/aahemm/SoloS3/internal/objects"
)

func (h *Handler) copyObject(w http.ResponseWriter, r *http.Request, bucket, key, requestID string) {
	resource := "/" + bucket + "/" + key
	in, srcResource, err := h.parseCopy(r, bucket, key)
	if err != nil {
		writeError(w, requestID, resource, err)
		return
	}
	exists, dbErr := h.Objects.Meta.BucketExists(r.Context(), bucket)
	if dbErr != nil {
		slog.Error("copy object", "err", dbErr, "request_id", requestID, "resource", resource)
		writeError(w, requestID, resource, fail(http.StatusInternalServerError, "InternalError", "We encountered an internal error. Please try again."))
		return
	}
	if !exists {
		writeError(w, requestID, resource, fail(http.StatusNotFound, "NoSuchBucket", "The specified bucket does not exist."))
		return
	}
	result, copyErr := h.Objects.Copy(r.Context(), in)
	if copyErr != nil {
		mapped := mapCopyError(copyErr)
		target := resource
		switch {
		case errors.Is(copyErr, meta.ErrNotFound):
			target = srcResource
		case errors.Is(copyErr, meta.ErrNoSuchBucket):
			target = "/" + in.SourceBucket
		}
		if mapped.Status >= 500 {
			slog.Error("copy object", "err", copyErr, "request_id", requestID, "resource", resource)
		}
		writeError(w, requestID, target, mapped)
		return
	}
	writeCopyResult(w, result)
}

func (h *Handler) parseCopy(r *http.Request, bucket, key string) (objects.CopyInput, string, *apiError) {
	if strings.ContainsRune(key, 0) {
		return objects.CopyInput{}, "", fail(http.StatusBadRequest, "InvalidArgument", "The object key contains a null byte.")
	}
	if len(key) > 1024 {
		return objects.CopyInput{}, "", fail(http.StatusBadRequest, "KeyTooLongError", "Your key is too long.")
	}
	if err := rejectExtraQuery(r, "CopyObject subresources are not implemented."); err != nil {
		return objects.CopyInput{}, "", err
	}
	if err := rejectUnsupported(r); err != nil {
		return objects.CopyInput{}, "", err
	}
	if err := checkACL(r); err != nil {
		return objects.CopyInput{}, "", err
	}
	if err := checkCopyChecksumAlgorithm(r); err != nil {
		return objects.CopyInput{}, "", err
	}
	if err := discardSignedBody(r); err != nil {
		return objects.CopyInput{}, "", err
	}
	srcBucket, srcKey, err := parseCopySource(r.Header.Get("X-Amz-Copy-Source"))
	if err != nil {
		return objects.CopyInput{}, "", err
	}
	srcResource := "/" + srcBucket + "/" + srcKey
	replaceMeta, err := directive(r.Header.Get("X-Amz-Metadata-Directive"), "x-amz-metadata-directive")
	if err != nil {
		return objects.CopyInput{}, srcResource, err
	}
	replaceTags, err := directive(r.Header.Get("X-Amz-Tagging-Directive"), "x-amz-tagging-directive")
	if err != nil {
		return objects.CopyInput{}, srcResource, err
	}
	storage, err := storageClass(r)
	if err != nil {
		return objects.CopyInput{}, srcResource, err
	}
	if h.OwnerID != "" {
		if got := r.Header.Get("X-Amz-Expected-Bucket-Owner"); got != "" && got != h.OwnerID {
			return objects.CopyInput{}, srcResource, fail(http.StatusForbidden, "AccessDenied", "The bucket owner does not match the expected owner.")
		}
		if got := r.Header.Get("X-Amz-Source-Expected-Bucket-Owner"); got != "" && got != h.OwnerID {
			return objects.CopyInput{}, srcResource, fail(http.StatusForbidden, "AccessDenied", "The source bucket owner does not match the expected owner.")
		}
	}
	if payer := r.Header.Get("X-Amz-Request-Payer"); payer != "" && !strings.EqualFold(payer, "requester") {
		return objects.CopyInput{}, srcResource, fail(http.StatusBadRequest, "InvalidArgument", "x-amz-request-payer must be requester.")
	}
	metaMap, err := userMetadata(r.Header)
	if err != nil {
		return objects.CopyInput{}, srcResource, err
	}
	tags, err := objectTags(r.Header.Get("X-Amz-Tagging"))
	if err != nil {
		return objects.CopyInput{}, srcResource, err
	}
	ifMatch, ifNone, err := preconditions(r)
	if err != nil {
		return objects.CopyInput{}, srcResource, err
	}
	srcMatch, srcNone, err := sourceMatch(r)
	if err != nil {
		return objects.CopyInput{}, srcResource, err
	}
	modified, hasModified, unmodified, hasUnmodified, err := sourceDates(r)
	if err != nil {
		return objects.CopyInput{}, srcResource, err
	}
	objectSHA, echo, compute, err := copyChecksum(r)
	if err != nil {
		return objects.CopyInput{}, srcResource, err
	}
	contentType := r.Header.Get("Content-Type")
	if replaceMeta && contentType == "" {
		contentType = "application/octet-stream"
	}
	return objects.CopyInput{
		Bucket:             bucket,
		Key:                key,
		SourceBucket:       srcBucket,
		SourceKey:          srcKey,
		ReplaceMetadata:    replaceMeta,
		ReplaceTags:        replaceTags,
		ContentType:        contentType,
		ContentDisposition: r.Header.Get("Content-Disposition"),
		ContentEncoding:    r.Header.Get("Content-Encoding"),
		ContentLanguage:    r.Header.Get("Content-Language"),
		CacheControl:       r.Header.Get("Cache-Control"),
		Expires:            r.Header.Get("Expires"),
		WebsiteRedirect:    r.Header.Get("X-Amz-Website-Redirect-Location"),
		StorageClass:       storage,
		UserMetadata:       metaMap,
		Tags:               tags,
		IfMatch:            ifMatch,
		IfNoneMatch:        ifNone,
		SourceIfMatch:      srcMatch,
		SourceIfNoneMatch:  srcNone,
		SourceModified:     modified,
		SourceUnmodified:   unmodified,
		HasModified:        hasModified,
		HasUnmodified:      hasUnmodified,
		ObjectSHA256:       objectSHA,
		ComputeSHA256:      compute,
		EchoChecksumSHA256: echo,
	}, srcResource, nil
}

func parseCopySource(raw string) (bucket, key string, err *apiError) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", "", fail(http.StatusBadRequest, "InvalidArgument", "x-amz-copy-source must be /bucket/key.")
	}
	if i := strings.IndexByte(raw, '?'); i >= 0 {
		q, qErr := url.ParseQuery(raw[i+1:])
		if qErr != nil || q.Get("versionId") != "" {
			return "", "", fail(http.StatusNotImplemented, "NotImplemented", "Versioning is not implemented.")
		}
		raw = raw[:i]
	}
	decoded, decErr := url.PathUnescape(raw)
	if decErr != nil {
		return "", "", fail(http.StatusBadRequest, "InvalidArgument", "x-amz-copy-source is not valid.")
	}
	decoded = strings.TrimPrefix(decoded, "/")
	bucket, key, ok := strings.Cut(decoded, "/")
	if !ok || bucket == "" || key == "" || strings.ContainsRune(key, 0) || len(key) > 1024 {
		return "", "", fail(http.StatusBadRequest, "InvalidArgument", "x-amz-copy-source must be /bucket/key.")
	}
	return bucket, key, nil
}

func directive(raw, name string) (bool, *apiError) {
	switch strings.ToUpper(strings.TrimSpace(raw)) {
	case "", "COPY":
		return false, nil
	case "REPLACE":
		return true, nil
	default:
		return false, fail(http.StatusBadRequest, "InvalidArgument", name+" must be COPY or REPLACE.")
	}
}

func sourceMatch(r *http.Request) (match, none string, err *apiError) {
	match = strings.TrimSpace(r.Header.Get("X-Amz-Copy-Source-If-Match"))
	none = strings.TrimSpace(r.Header.Get("X-Amz-Copy-Source-If-None-Match"))
	if match != "" && none != "" {
		return "", "", fail(http.StatusBadRequest, "InvalidArgument", "x-amz-copy-source-if-match and x-amz-copy-source-if-none-match cannot both be set.")
	}
	if match != "" {
		etag, err := unquoteETag(match)
		if err != nil {
			return "", "", err
		}
		match = etag
	}
	if none != "" && none != "*" {
		etag, err := unquoteETag(none)
		if err != nil {
			return "", "", err
		}
		none = etag
	}
	return match, none, nil
}

func unquoteETag(s string) (string, *apiError) {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "W/") || strings.Contains(s, ",") || s == "" {
		return "", fail(http.StatusBadRequest, "InvalidArgument", "The ETag precondition must be a single ETag.")
	}
	s = strings.TrimPrefix(s, `"`)
	s = strings.TrimSuffix(s, `"`)
	if s == "" {
		return "", fail(http.StatusBadRequest, "InvalidArgument", "The ETag precondition must be a single ETag.")
	}
	return s, nil
}

func sourceDates(r *http.Request) (modified time.Time, hasModified bool, unmodified time.Time, hasUnmodified bool, err *apiError) {
	if raw := r.Header.Get("X-Amz-Copy-Source-If-Modified-Since"); raw != "" {
		t, parseErr := http.ParseTime(raw)
		if parseErr != nil {
			return time.Time{}, false, time.Time{}, false, fail(http.StatusBadRequest, "InvalidArgument", "x-amz-copy-source-if-modified-since is not a valid HTTP date.")
		}
		modified, hasModified = t, true
	}
	if raw := r.Header.Get("X-Amz-Copy-Source-If-Unmodified-Since"); raw != "" {
		t, parseErr := http.ParseTime(raw)
		if parseErr != nil {
			return time.Time{}, false, time.Time{}, false, fail(http.StatusBadRequest, "InvalidArgument", "x-amz-copy-source-if-unmodified-since is not a valid HTTP date.")
		}
		unmodified, hasUnmodified = t, true
	}
	return modified, hasModified, unmodified, hasUnmodified, nil
}

func copyChecksum(r *http.Request) (sum []byte, echo, compute bool, err *apiError) {
	if v := r.Header.Get("X-Amz-Checksum-Sha256"); v != "" {
		decoded, decErr := decodeSHA256(v)
		if decErr != nil {
			return nil, false, false, fail(http.StatusBadRequest, "InvalidArgument", "x-amz-checksum-sha256 is not a valid checksum.")
		}
		sum = decoded
		echo = true
	}
	if strings.EqualFold(r.Header.Get("X-Amz-Checksum-Algorithm"), "SHA256") {
		compute = true
		echo = true
	}
	return sum, echo, compute, nil
}

func checkCopyChecksumAlgorithm(r *http.Request) *apiError {
	switch strings.ToUpper(r.Header.Get("X-Amz-Checksum-Algorithm")) {
	case "", "SHA256", "MD5":
		return nil
	default:
		return fail(http.StatusBadRequest, "InvalidRequest", "The checksum algorithm you specified is not supported.")
	}
}

// discardSignedBody checks the signed CopyObject body and drops it.
// The bytes that are stored come from x-amz-copy-source, not from this body.
func discardSignedBody(r *http.Request) *apiError {
	if r.ContentLength > 1<<20 {
		return fail(http.StatusBadRequest, "InvalidArgument", "CopyObject does not accept a request body.")
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20+1))
	if err != nil {
		return fail(http.StatusBadRequest, "InvalidArgument", "CopyObject does not accept a request body.")
	}
	if len(body) > 1<<20 {
		return fail(http.StatusBadRequest, "InvalidArgument", "CopyObject does not accept a request body.")
	}
	if err := checkDeclaredSHA256(r, body); err != nil {
		return err
	}
	if v := r.Header.Get("Content-Md5"); v != "" {
		sum, decErr := base64.StdEncoding.DecodeString(v)
		got := md5.Sum(body)
		if decErr != nil || len(sum) != md5.Size || !bytesEqual(sum, got[:]) {
			return fail(http.StatusBadRequest, "BadDigest", "The Content-MD5 you specified did not match what we received.")
		}
	}
	if v := r.Header.Get("X-Amz-Checksum-Md5"); v != "" {
		sum, decErr := base64.StdEncoding.DecodeString(v)
		got := md5.Sum(body)
		if decErr != nil || len(sum) != md5.Size || !bytesEqual(sum, got[:]) {
			return fail(http.StatusBadRequest, "BadDigest", "The Content-MD5 you specified did not match what we received.")
		}
	}
	return nil
}

func mapCopyError(err error) *apiError {
	switch {
	case errors.Is(err, objects.ErrSameObject):
		return fail(http.StatusBadRequest, "InvalidRequest", "This copy request is illegal because it is trying to copy an object to itself without changing the object's metadata.")
	case errors.Is(err, meta.ErrNotFound):
		return fail(http.StatusNotFound, "NoSuchKey", "The specified key does not exist.")
	default:
		return mapPutError(err)
	}
}

func writeCopyResult(w http.ResponseWriter, result objects.CopyResult) {
	w.Header().Set("Content-Type", "application/xml")
	w.Header().Set("ETag", result.ETag)
	checksum := ""
	if result.ChecksumSHA256 != "" {
		w.Header().Set("x-amz-checksum-sha256", result.ChecksumSHA256)
		w.Header().Set("x-amz-checksum-type", "FULL_OBJECT")
		checksum = "<ChecksumSHA256>" + xmlText(result.ChecksumSHA256) + "</ChecksumSHA256>"
	}
	body := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>`+"\n"+
		`<CopyObjectResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><LastModified>%s</LastModified><ETag>%s</ETag>%s</CopyObjectResult>`,
		result.LastModified.UTC().Format("2006-01-02T15:04:05.000Z"),
		xmlText(result.ETag),
		checksum)
	w.Header().Set("Content-Length", fmt.Sprintf("%d", len(body)))
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, body)
}
