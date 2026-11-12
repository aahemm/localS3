package s3

import (
	"crypto/md5"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"

	"github.com/aahemm/SoloS3/internal/meta"
	"github.com/aahemm/SoloS3/internal/objects"
	"github.com/aahemm/SoloS3/internal/sigv4"
)

func (h *Handler) putObject(w http.ResponseWriter, r *http.Request, bucket, key, requestID string) {
	resource := "/" + bucket + "/" + key
	if err := h.authorize(r); err != nil {
		writeError(w, requestID, resource, err)
		return
	}
	if r.Header.Get("X-Amz-Copy-Source") != "" {
		h.copyObject(w, r, bucket, key, requestID)
		return
	}
	in, err := h.parsePut(r, bucket, key)
	if err != nil {
		writeError(w, requestID, resource, err)
		return
	}
	result, putErr := h.Objects.Put(r.Context(), in)
	if putErr != nil {
		mapped := mapPutError(putErr)
		if mapped.Status >= 500 {
			slog.Error("put object", "err", putErr, "request_id", requestID, "resource", resource)
		}
		writeError(w, requestID, resource, mapped)
		return
	}
	w.Header().Set("ETag", result.ETag)
	if result.ChecksumSHA256 != "" {
		w.Header().Set("x-amz-checksum-sha256", result.ChecksumSHA256)
		w.Header().Set("x-amz-checksum-type", "FULL_OBJECT")
	}
	w.Header().Set("Content-Length", "0")
	w.WriteHeader(http.StatusOK)
}

func (h *Handler) parsePut(r *http.Request, bucket, key string) (objects.Input, *apiError) {
	if strings.ContainsRune(key, 0) {
		return objects.Input{}, fail(http.StatusBadRequest, "InvalidArgument", "The object key contains a null byte.")
	}
	if len(key) > 1024 {
		return objects.Input{}, fail(http.StatusBadRequest, "KeyTooLongError", "Your key is too long.")
	}
	if err := rejectExtraQuery(r, "PutObject subresources are not implemented."); err != nil {
		return objects.Input{}, err
	}
	if err := rejectUnsupported(r); err != nil {
		return objects.Input{}, err
	}
	if err := checkACL(r); err != nil {
		return objects.Input{}, err
	}
	storage, err := storageClass(r)
	if err != nil {
		return objects.Input{}, err
	}
	if h.OwnerID != "" {
		if got := r.Header.Get("X-Amz-Expected-Bucket-Owner"); got != "" && got != h.OwnerID {
			return objects.Input{}, fail(http.StatusForbidden, "AccessDenied", "The bucket owner does not match the expected owner.")
		}
	}
	if payer := r.Header.Get("X-Amz-Request-Payer"); payer != "" && !strings.EqualFold(payer, "requester") {
		return objects.Input{}, fail(http.StatusBadRequest, "InvalidArgument", "x-amz-request-payer must be requester.")
	}
	metaMap, err := userMetadata(r.Header)
	if err != nil {
		return objects.Input{}, err
	}
	tags, err := objectTags(r.Header.Get("X-Amz-Tagging"))
	if err != nil {
		return objects.Input{}, err
	}
	ifMatch, ifNone, err := preconditions(r)
	if err != nil {
		return objects.Input{}, err
	}
	md5Sum, shaSum, echoSHA, err := checksums(r)
	if err != nil {
		return objects.Input{}, err
	}
	contentType := r.Header.Get("Content-Type")
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	return objects.Input{
		Bucket:             bucket,
		Key:                key,
		Body:               r.Body,
		ContentLength:      r.ContentLength,
		HasLength:          r.ContentLength >= 0,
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
		ContentMD5:         md5Sum,
		SHA256:             shaSum,
		EchoChecksumSHA256: echoSHA,
		IfMatch:            ifMatch,
		IfNoneMatch:        ifNone,
	}, nil
}

// declaredPayload is the x-amz-content-sha256 value. Header auth must send it.
// A presigned URL may omit it. Signature verification then uses UNSIGNED-PAYLOAD,
// which is what the AWS SDK writes into a presigned PutObject.
func declaredPayload(r *http.Request) string {
	payload := sigv4.PayloadHash(r)
	if payload == "" && r.Header.Get("Authorization") == "" && r.URL.Query().Get("X-Amz-Algorithm") != "" {
		return "UNSIGNED-PAYLOAD"
	}
	return payload
}

// rejectExtraQuery refuses S3 subresources. x-amz-* stays because presigned
// URLs put the signature there. x-id is the operation name the AWS SDK appends
// (for example ?x-id=PutObject) and is not a subresource.
func rejectExtraQuery(r *http.Request, message string) *apiError {
	for key := range r.URL.Query() {
		lower := strings.ToLower(key)
		if strings.HasPrefix(lower, "x-amz-") || lower == "x-id" {
			continue
		}
		return fail(http.StatusNotImplemented, "NotImplemented", message)
	}
	return nil
}

func rejectUnsupported(r *http.Request) *apiError {
	payload := declaredPayload(r)
	if strings.HasPrefix(payload, "STREAMING-") || strings.Contains(strings.ToLower(r.Header.Get("Content-Encoding")), "aws-chunked") {
		return fail(http.StatusNotImplemented, "NotImplemented", "aws-chunked uploads are not implemented. Sign the raw body, or set x-amz-content-sha256 to UNSIGNED-PAYLOAD.")
	}
	if payload == "" {
		return fail(http.StatusBadRequest, "InvalidRequest", "Missing the x-amz-content-sha256 header.")
	}
	for name := range r.Header {
		lower := strings.ToLower(name)
		switch {
		case strings.Contains(lower, "server-side-encryption"):
			return fail(http.StatusNotImplemented, "NotImplemented", "Server-side encryption is not implemented.")
		case strings.HasPrefix(lower, "x-amz-object-lock"):
			return fail(http.StatusNotImplemented, "NotImplemented", "Object Lock is not implemented.")
		case lower == "x-amz-write-offset-bytes":
			return fail(http.StatusNotImplemented, "NotImplemented", "Append writes are not implemented.")
		}
	}
	for _, name := range []string{
		"X-Amz-Checksum-Crc32", "X-Amz-Checksum-Crc32c", "X-Amz-Checksum-Crc64nvme",
		"X-Amz-Checksum-Sha1", "X-Amz-Checksum-Sha512",
		"X-Amz-Checksum-Xxhash64", "X-Amz-Checksum-Xxhash3", "X-Amz-Checksum-Xxhash128",
	} {
		if r.Header.Get(name) != "" {
			return fail(http.StatusNotImplemented, "NotImplemented", "This checksum algorithm is not implemented. Use Content-MD5 or x-amz-checksum-sha256.")
		}
	}
	switch strings.ToUpper(r.Header.Get("X-Amz-Sdk-Checksum-Algorithm")) {
	case "", "SHA256", "MD5":
	default:
		return fail(http.StatusNotImplemented, "NotImplemented", "This checksum algorithm is not implemented. Use SHA256 or MD5.")
	}
	if strings.EqualFold(r.Header.Get("X-Amz-Sdk-Checksum-Algorithm"), "SHA256") && r.Header.Get("X-Amz-Checksum-Sha256") == "" {
		return fail(http.StatusBadRequest, "InvalidRequest", "x-amz-sdk-checksum-algorithm requires x-amz-checksum-sha256.")
	}
	if strings.EqualFold(r.Header.Get("X-Amz-Sdk-Checksum-Algorithm"), "MD5") && r.Header.Get("Content-Md5") == "" && r.Header.Get("X-Amz-Checksum-Md5") == "" {
		return fail(http.StatusBadRequest, "InvalidRequest", "x-amz-sdk-checksum-algorithm requires Content-MD5 or x-amz-checksum-md5.")
	}
	if v := r.Header.Get("X-Amz-Checksum-Type"); v != "" && !strings.EqualFold(v, "FULL_OBJECT") {
		return fail(http.StatusBadRequest, "InvalidArgument", "x-amz-checksum-type must be FULL_OBJECT for PutObject.")
	}
	return nil
}

func checkACL(r *http.Request) *apiError {
	for name := range r.Header {
		lower := strings.ToLower(name)
		if strings.HasPrefix(lower, "x-amz-grant-") {
			return fail(http.StatusBadRequest, "AccessControlListNotSupported", "The bucket does not allow ACLs.")
		}
	}
	switch strings.ToLower(r.Header.Get("X-Amz-Acl")) {
	case "", "private", "bucket-owner-full-control":
		return nil
	default:
		return fail(http.StatusBadRequest, "AccessControlListNotSupported", "The bucket does not allow ACLs.")
	}
}

func storageClass(r *http.Request) (string, *apiError) {
	switch r.Header.Get("X-Amz-Storage-Class") {
	case "", "STANDARD":
		return "STANDARD", nil
	default:
		return "", fail(http.StatusBadRequest, "InvalidStorageClass", "The storage class you specified is not valid.")
	}
}

func userMetadata(h http.Header) (map[string]string, *apiError) {
	out := map[string]string{}
	var size int
	for name, vals := range h {
		const prefix = "X-Amz-Meta-"
		if !strings.HasPrefix(name, prefix) || len(vals) == 0 {
			continue
		}
		key := name[len(prefix):]
		val := strings.Join(vals, ",")
		size += len(key) + len(val)
		if size > 2048 {
			return nil, fail(http.StatusBadRequest, "MetadataTooLarge", "Your metadata headers exceed the maximum allowed metadata size.")
		}
		out[key] = val
	}
	return out, nil
}

func objectTags(raw string) (map[string]string, *apiError) {
	if raw == "" {
		return map[string]string{}, nil
	}
	values, err := url.ParseQuery(raw)
	if err != nil {
		return nil, fail(http.StatusBadRequest, "InvalidTag", "The tagging header is not valid.")
	}
	if len(values) > 10 {
		return nil, fail(http.StatusBadRequest, "InvalidTag", "The tagging header is not valid.")
	}
	out := make(map[string]string, len(values))
	for key, vals := range values {
		if len(vals) != 1 || key == "" || len(key) > 128 || len(vals[0]) > 256 {
			return nil, fail(http.StatusBadRequest, "InvalidTag", "The tagging header is not valid.")
		}
		out[key] = vals[0]
	}
	return out, nil
}

func preconditions(r *http.Request) (ifMatch string, ifNone bool, err *apiError) {
	match := strings.TrimSpace(r.Header.Get("If-Match"))
	none := strings.TrimSpace(r.Header.Get("If-None-Match"))
	if match != "" && none != "" {
		return "", false, fail(http.StatusBadRequest, "InvalidArgument", "If-Match and If-None-Match cannot both be set.")
	}
	if none != "" {
		if none != "*" {
			return "", false, fail(http.StatusBadRequest, "InvalidArgument", "If-None-Match only accepts * for PutObject.")
		}
		return "", true, nil
	}
	if match == "" {
		return "", false, nil
	}
	if strings.HasPrefix(match, "W/") || strings.Contains(match, ",") {
		return "", false, fail(http.StatusBadRequest, "InvalidArgument", "If-Match must be a single ETag.")
	}
	match = strings.TrimPrefix(match, `"`)
	match = strings.TrimSuffix(match, `"`)
	if match == "" {
		return "", false, fail(http.StatusBadRequest, "InvalidArgument", "If-Match must be a single ETag.")
	}
	return match, false, nil
}

func checksums(r *http.Request) (md5Sum, shaSum []byte, echoSHA bool, err *apiError) {
	if v := r.Header.Get("Content-Md5"); v != "" {
		sum, decErr := base64.StdEncoding.DecodeString(v)
		if decErr != nil || len(sum) != md5.Size {
			return nil, nil, false, fail(http.StatusBadRequest, "InvalidDigest", "The Content-MD5 you specified is not valid.")
		}
		md5Sum = sum
	}
	if v := r.Header.Get("X-Amz-Checksum-Md5"); v != "" {
		sum, decErr := base64.StdEncoding.DecodeString(v)
		if decErr != nil || len(sum) != md5.Size {
			return nil, nil, false, fail(http.StatusBadRequest, "InvalidDigest", "The Content-MD5 you specified is not valid.")
		}
		if md5Sum != nil && string(md5Sum) != string(sum) {
			return nil, nil, false, fail(http.StatusBadRequest, "InvalidArgument", "Content-MD5 and x-amz-checksum-md5 do not match.")
		}
		md5Sum = sum
	}
	if v := r.Header.Get("X-Amz-Checksum-Sha256"); v != "" {
		sum, decErr := decodeSHA256(v)
		if decErr != nil {
			return nil, nil, false, fail(http.StatusBadRequest, "InvalidArgument", "x-amz-checksum-sha256 is not a valid checksum.")
		}
		shaSum = sum
		echoSHA = true
	}
	payload := declaredPayload(r)
	if payload != "UNSIGNED-PAYLOAD" {
		sum, decErr := hex.DecodeString(payload)
		if decErr != nil || len(sum) != sha256.Size {
			return nil, nil, false, fail(http.StatusBadRequest, "InvalidArgument", "x-amz-content-sha256 must be UNSIGNED-PAYLOAD or the hex SHA256 of the body.")
		}
		if shaSum != nil && string(shaSum) != string(sum) {
			return nil, nil, false, fail(http.StatusBadRequest, "InvalidArgument", "x-amz-checksum-sha256 does not match x-amz-content-sha256.")
		}
		shaSum = sum
	}
	return md5Sum, shaSum, echoSHA, nil
}

func decodeSHA256(v string) ([]byte, error) {
	if len(v) == hex.EncodedLen(sha256.Size) {
		if sum, err := hex.DecodeString(v); err == nil && len(sum) == sha256.Size {
			return sum, nil
		}
	}
	sum, err := base64.StdEncoding.DecodeString(v)
	if err != nil || len(sum) != sha256.Size {
		return nil, errors.New("bad sha256")
	}
	return sum, nil
}

func mapPutError(err error) *apiError {
	switch {
	case errors.Is(err, meta.ErrNoSuchBucket):
		return fail(http.StatusNotFound, "NoSuchBucket", "The specified bucket does not exist.")
	case errors.Is(err, objects.ErrPrecondition):
		return fail(http.StatusPreconditionFailed, "PreconditionFailed", "At least one of the pre-conditions you specified did not hold.")
	case errors.Is(err, objects.ErrConflict):
		return fail(http.StatusConflict, "ConditionalRequestConflict", "The conditional request cannot be completed because the object was modified by another request.")
	case errors.Is(err, objects.ErrBadDigest):
		return fail(http.StatusBadRequest, "BadDigest", "The Content-MD5 you specified did not match what we received.")
	case errors.Is(err, objects.ErrSHA256):
		return fail(http.StatusBadRequest, "BadDigest", "The SHA256 you specified did not match the calculated checksum.")
	case errors.Is(err, objects.ErrIncomplete):
		return fail(http.StatusBadRequest, "IncompleteBody", "You did not provide the number of bytes specified by the Content-Length HTTP header.")
	case errors.Is(err, objects.ErrTooLarge):
		return fail(http.StatusBadRequest, "EntityTooLarge", "Your proposed upload exceeds the maximum allowed object size of 5 GiB.")
	default:
		return fail(http.StatusInternalServerError, "InternalError", "We encountered an internal error. Please try again.")
	}
}
