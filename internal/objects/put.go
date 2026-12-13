// Package objects implements LocalS3's PutObject, GetObject, and CopyObject
// over the local-filesystem store.
package objects

import (
	"crypto/md5"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"hash"
	"io"
	"os"
	"time"

	"github.com/aahemm/localS3/internal/config"
	"github.com/aahemm/localS3/internal/store"
)

var (
	ErrPrecondition = errors.New("precondition failed")
	ErrConflict     = errors.New("conditional request conflict")
	ErrBadDigest    = errors.New("content-md5 mismatch")
	ErrSHA256       = errors.New("sha256 mismatch")
	ErrIncomplete   = errors.New("incomplete body")
	ErrTooLarge     = errors.New("entity too large")
	ErrNotModified  = errors.New("not modified")
)

// bodyBuffer is the read slice size while hashing the upload into the
// scratch file. It is a memory bound, not a stored chunk: the whole object
// becomes one blob.
const bodyBuffer = 1 << 20

// Input is one PutObject call after the HTTP headers have been validated.
type Input struct {
	Bucket             string
	Key                string
	Body               io.Reader
	ContentLength      int64
	HasLength          bool
	ContentType        string
	ContentDisposition string
	ContentEncoding    string
	ContentLanguage    string
	CacheControl       string
	Expires            string
	WebsiteRedirect    string
	StorageClass       string
	UserMetadata       map[string]string
	Tags               map[string]string
	ContentMD5         []byte
	SHA256             []byte
	ComputeSHA256      bool
	EchoChecksumSHA256 bool
	IfMatch            string
	IfNoneMatch        bool
}

// Result is the success response for PutObject.
type Result struct {
	ETag           string
	ChecksumSHA256 string
}

// Service stores whole objects. A success means the record and every byte are
// on disk and fsynced.
type Service struct {
	Store *store.Store
}

func (s *Service) Put(in Input) (Result, error) {
	exists, err := s.Store.BucketExists(in.Bucket)
	if err != nil {
		return Result{}, err
	}
	if !exists {
		return Result{}, store.ErrNoSuchBucket
	}
	if in.HasLength && in.ContentLength > config.MaxPutObjectBytes {
		return Result{}, ErrTooLarge
	}
	if err := s.precheck(in); err != nil {
		return Result{}, err
	}

	scratch, err := s.Store.TempFile(in.Bucket)
	if err != nil {
		return Result{}, err
	}
	defer func() {
		if scratch != nil {
			_ = scratch.Close()
			_ = os.Remove(scratch.Name())
		}
	}()

	sum, shaSum, size, err := s.writeBody(scratch, in)
	if err != nil {
		return Result{}, err
	}
	if err := scratch.Sync(); err != nil {
		return Result{}, err
	}
	scratchPath := scratch.Name()
	if err := scratch.Close(); err != nil {
		return Result{}, err
	}
	scratch = nil

	etag := hex.EncodeToString(sum)
	obj := store.Object{
		Key:                in.Key,
		Size:               size,
		ETag:               etag,
		ContentType:        in.ContentType,
		ContentDisposition: in.ContentDisposition,
		ContentEncoding:    in.ContentEncoding,
		ContentLanguage:    in.ContentLanguage,
		CacheControl:       in.CacheControl,
		Expires:            in.Expires,
		WebsiteRedirect:    in.WebsiteRedirect,
		StorageClass:       in.StorageClass,
		UserMetadata:       in.UserMetadata,
		Tags:               in.Tags,
	}
	if in.SHA256 != nil || in.ComputeSHA256 {
		obj.ChecksumSHA256 = base64.StdEncoding.EncodeToString(shaSum)
	}
	pubErr := s.Store.Publish(in.Bucket, in.Key, scratchPath, obj, store.Precondition{
		IfMatch:     in.IfMatch,
		IfNoneMatch: in.IfNoneMatch,
	})
	if pubErr != nil {
		_ = os.Remove(scratchPath)
		if errors.Is(pubErr, store.ErrCondition) {
			return Result{}, ErrConflict
		}
		return Result{}, pubErr
	}
	out := Result{ETag: `"` + etag + `"`}
	if in.EchoChecksumSHA256 {
		out.ChecksumSHA256 = obj.ChecksumSHA256
	}
	return out, nil
}

func (s *Service) precheck(in Input) error {
	if !in.IfNoneMatch && in.IfMatch == "" {
		return nil
	}
	cur, err := s.Store.Object(in.Bucket, in.Key)
	if errors.Is(err, store.ErrNotFound) {
		if in.IfMatch != "" {
			return ErrPrecondition
		}
		return nil
	}
	if err != nil {
		return err
	}
	if in.IfNoneMatch {
		return ErrPrecondition
	}
	if in.IfMatch != "" && cur.ETag != in.IfMatch {
		return ErrPrecondition
	}
	return nil
}

// writeBody streams the request body into w while hashing it. It returns the
// MD5 and, when one was requested, the SHA-256 of the whole body, plus the
// byte count. Any precondition on the digests is checked here, before the
// scratch file is renamed into place.
func (s *Service) writeBody(w io.Writer, in Input) (md5Sum, shaSum []byte, size int64, err error) {
	mdHash := md5.New()
	var sha hash.Hash
	if in.SHA256 != nil || in.ComputeSHA256 {
		sha = sha256.New()
	}
	buf := make([]byte, bodyBuffer)
	var total int64
	for {
		if in.HasLength && total == in.ContentLength {
			break
		}
		want := len(buf)
		if in.HasLength {
			remain := in.ContentLength - total
			if remain < int64(want) {
				want = int(remain)
			}
		}
		n, readErr := readChunk(in.Body, buf[:want])
		if n > 0 {
			if total+int64(n) > config.MaxPutObjectBytes {
				return nil, nil, 0, ErrTooLarge
			}
			part := buf[:n]
			_, _ = mdHash.Write(part)
			if sha != nil {
				_, _ = sha.Write(part)
			}
			if _, werr := w.Write(part); werr != nil {
				return nil, nil, 0, werr
			}
			total += int64(n)
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			if errors.Is(readErr, io.ErrUnexpectedEOF) {
				return nil, nil, 0, ErrIncomplete
			}
			return nil, nil, 0, readErr
		}
		if n == 0 {
			return nil, nil, 0, ErrIncomplete
		}
	}
	if in.HasLength && total != in.ContentLength {
		return nil, nil, 0, ErrIncomplete
	}
	md5Sum = mdHash.Sum(nil)
	if in.ContentMD5 != nil && !bytesEqual(md5Sum, in.ContentMD5) {
		return nil, nil, 0, ErrBadDigest
	}
	if sha != nil {
		shaSum = sha.Sum(nil)
		if in.SHA256 != nil && !bytesEqual(shaSum, in.SHA256) {
			return nil, nil, 0, ErrSHA256
		}
	}
	return md5Sum, shaSum, total, nil
}

// Sweep deletes scratch files and blobs that no record names, older than the
// orphan TTL. See store.Sweep.
func (s *Service) Sweep(ttl time.Duration) error {
	return s.Store.Sweep(ttl, time.Now())
}

func readChunk(r io.Reader, dst []byte) (int, error) {
	n := 0
	for n < len(dst) {
		nn, err := r.Read(dst[n:])
		n += nn
		if err != nil {
			return n, err
		}
	}
	return n, nil
}

func bytesEqual(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	diff := byte(0)
	for i := range a {
		diff |= a[i] ^ b[i]
	}
	return diff == 0
}
