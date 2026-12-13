package objects

import (
	"os"
	"strings"
	"time"

	"github.com/aahemm/localS3/internal/store"
)

// GetInput is one GetObject call after the HTTP headers have been validated.
// The conditional fields follow RFC 7232 evaluation order: If-Match, then
// If-Unmodified-Since when no If-Match was sent, then If-None-Match, then
// If-Modified-Since when no If-None-Match was sent. Each ETag list entry is
// an unquoted ETag or `*`.
type GetInput struct {
	Bucket             string
	Key                string
	IfMatch            []string
	IfNoneMatch        []string
	IfModifiedSince    time.Time
	HasModifiedSince   bool
	IfUnmodifiedSince  time.Time
	HasUnmodifiedSince bool
	ChecksumMode       bool
}

// GetResult is the object's record plus an open handle on its bytes. The
// caller must close the handle.
type GetResult struct {
	Object store.Object
	Body   *os.File
}

// Get reads one object from the local filesystem. The record and the byte
// handle are taken under the bucket's shared lock, so what the conditionals
// are evaluated against is exactly the bytes being served.
func (s *Service) Get(in GetInput) (GetResult, error) {
	obj, body, err := s.Store.OpenObject(in.Bucket, in.Key)
	if err != nil {
		return GetResult{}, err
	}
	modified := obj.UpdatedAt.UTC().Truncate(time.Second)
	if len(in.IfMatch) > 0 && !etagMatches(in.IfMatch, obj.ETag) {
		body.Close()
		return GetResult{Object: obj}, ErrPrecondition
	}
	if len(in.IfMatch) == 0 && in.HasUnmodifiedSince && modified.After(in.IfUnmodifiedSince.Truncate(time.Second)) {
		body.Close()
		return GetResult{Object: obj}, ErrPrecondition
	}
	if len(in.IfNoneMatch) > 0 && etagMatches(in.IfNoneMatch, obj.ETag) {
		body.Close()
		return GetResult{Object: obj}, ErrNotModified
	}
	if len(in.IfNoneMatch) == 0 && in.HasModifiedSince && !modified.After(in.IfModifiedSince.Truncate(time.Second)) {
		body.Close()
		return GetResult{Object: obj}, ErrNotModified
	}
	return GetResult{Object: obj, Body: body}, nil
}

// etagMatches reports whether the current ETag satisfies an If-Match or
// If-None-Match list. `*` matches any existing object; the caller only
// reaches this check for an object that exists. ETags are hex MD5s, so the
// comparison is case-insensitive.
func etagMatches(etags []string, current string) bool {
	for _, e := range etags {
		if e == "*" || strings.EqualFold(e, current) {
			return true
		}
	}
	return false
}
