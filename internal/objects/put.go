// Package objects implements PutObject against SeaweedFS volumes and Postgres.
package objects

import (
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"hash"
	"io"
	"time"

	"github.com/aahemm/SoloS3/internal/config"
	"github.com/aahemm/SoloS3/internal/meta"
	"github.com/aahemm/SoloS3/internal/weed"
)

var (
	ErrPrecondition = errors.New("precondition failed")
	ErrConflict     = errors.New("conditional request conflict")
	ErrBadDigest    = errors.New("content-md5 mismatch")
	ErrSHA256       = errors.New("sha256 mismatch")
	ErrIncomplete   = errors.New("incomplete body")
	ErrTooLarge     = errors.New("entity too large")
)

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

// Service stores whole objects. A success means the object row and every byte are durable.
type Service struct {
	Meta      *meta.Store
	Weed      *weed.Client
	ChunkSize int
}

func (s *Service) Put(ctx context.Context, in Input) (Result, error) {
	if s.ChunkSize <= 0 {
		s.ChunkSize = config.DefaultChunkBytes
	}
	exists, err := s.Meta.BucketExists(ctx, in.Bucket)
	if err != nil {
		return Result{}, err
	}
	if !exists {
		return Result{}, meta.ErrNoSuchBucket
	}
	if in.HasLength && in.ContentLength > config.MaxPutObjectBytes {
		return Result{}, ErrTooLarge
	}
	if err := s.precheck(ctx, in); err != nil {
		return Result{}, err
	}

	chunks, sum, shaSum, err := s.writeBody(ctx, in)
	if err != nil {
		return Result{}, err
	}
	etag := hex.EncodeToString(sum)
	obj := meta.Object{
		Bucket:             in.Bucket,
		Key:                in.Key,
		Size:               sizeOf(chunks),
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
	garbage, err := s.Meta.CommitPut(ctx, obj, chunks, meta.Precondition{
		IfMatch:     in.IfMatch,
		IfNoneMatch: in.IfNoneMatch,
	})
	if errors.Is(err, meta.ErrCondition) {
		s.abort(ctx, fids(chunks))
		return Result{}, ErrConflict
	}
	if err != nil {
		s.abort(ctx, fids(chunks))
		return Result{}, err
	}
	s.deleteFids(ctx, garbage)
	out := Result{ETag: `"` + etag + `"`}
	if in.EchoChecksumSHA256 {
		out.ChecksumSHA256 = obj.ChecksumSHA256
	}
	return out, nil
}

func (s *Service) precheck(ctx context.Context, in Input) error {
	if !in.IfNoneMatch && in.IfMatch == "" {
		return nil
	}
	cur, err := s.Meta.GetObject(ctx, in.Bucket, in.Key)
	if errors.Is(err, meta.ErrNotFound) {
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

func (s *Service) writeBody(ctx context.Context, in Input) ([]meta.Chunk, []byte, []byte, error) {
	md := md5.New()
	var sha hash.Hash
	if in.SHA256 != nil || in.ComputeSHA256 {
		sha = sha256.New()
	}
	var chunks []meta.Chunk
	var total int64
	buf := make([]byte, s.ChunkSize)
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
		n, err := readChunk(in.Body, buf[:want])
		if n > 0 {
			if total+int64(n) > config.MaxPutObjectBytes {
				s.abort(ctx, fids(chunks))
				return nil, nil, nil, ErrTooLarge
			}
			part := buf[:n]
			_, _ = md.Write(part)
			if sha != nil {
				_, _ = sha.Write(part)
			}
			ch, werr := s.putChunk(ctx, in.Bucket, total, part, len(chunks))
			if werr != nil {
				s.abort(ctx, fids(chunks))
				return nil, nil, nil, werr
			}
			chunks = append(chunks, ch)
			total += int64(n)
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			s.abort(ctx, fids(chunks))
			if errors.Is(err, io.ErrUnexpectedEOF) {
				return nil, nil, nil, ErrIncomplete
			}
			return nil, nil, nil, err
		}
		if n == 0 {
			s.abort(ctx, fids(chunks))
			return nil, nil, nil, io.ErrUnexpectedEOF
		}
	}
	if in.HasLength && total != in.ContentLength {
		s.abort(ctx, fids(chunks))
		return nil, nil, nil, ErrIncomplete
	}
	sum := md.Sum(nil)
	if in.ContentMD5 != nil && !bytesEqual(sum, in.ContentMD5) {
		s.abort(ctx, fids(chunks))
		return nil, nil, nil, ErrBadDigest
	}
	var shaSum []byte
	if sha != nil {
		shaSum = sha.Sum(nil)
		if in.SHA256 != nil && !bytesEqual(shaSum, in.SHA256) {
			s.abort(ctx, fids(chunks))
			return nil, nil, nil, ErrSHA256
		}
	}
	return chunks, sum, shaSum, nil
}

func (s *Service) putChunk(ctx context.Context, bucket string, offset int64, body []byte, index int) (meta.Chunk, error) {
	assigned, err := s.Weed.Assign(ctx, bucket, int64(len(body)))
	if err != nil {
		return meta.Chunk{}, err
	}
	if err := s.Meta.InsertPending(ctx, assigned.Fid); err != nil {
		_ = s.Weed.Delete(ctx, assigned.Fid)
		return meta.Chunk{}, err
	}
	if err := s.Weed.Upload(ctx, assigned, body); err != nil {
		s.abort(ctx, []string{assigned.Fid})
		return meta.Chunk{}, err
	}
	return meta.Chunk{Index: index, Fid: assigned.Fid, Offset: offset, Size: int64(len(body))}, nil
}

func (s *Service) abort(ctx context.Context, fids []string) {
	if len(fids) == 0 {
		return
	}
	s.deleteFids(ctx, fids)
	_ = s.Meta.DeletePending(ctx, fids)
}

func (s *Service) deleteFids(ctx context.Context, ids []string) {
	if len(ids) == 0 {
		return
	}
	ctx = context.WithoutCancel(ctx)
	var failed []string
	fids := ids
	for _, fid := range ids {
		dctx, cancel := weed.DeleteTimeout(ctx)
		err := s.Weed.Delete(dctx, fid)
		cancel()
		if err != nil {
			failed = append(failed, fid)
		}
	}
	if len(failed) > 0 {
		_ = s.Meta.RecordGarbage(context.WithoutCancel(ctx), failed)
		return
	}
	_ = s.Meta.ForgetGarbage(context.WithoutCancel(ctx), fids)
}

// Sweep deletes needles left behind by a crashed upload or a failed volume DELETE.
// It claims each file id before the volume DELETE. A commit that still holds the
// pending row publishes that file id, and this pass leaves its bytes alone.
func (s *Service) Sweep(ctx context.Context, pendingTTL time.Duration) error {
	if pendingTTL <= 0 {
		pendingTTL = config.DefaultPendingTTL
	}
	return s.Meta.Reap(ctx, time.Now().Add(-pendingTTL), 100, func(fid string) error {
		dctx, cancel := weed.DeleteTimeout(context.WithoutCancel(ctx))
		defer cancel()
		return s.Weed.Delete(dctx, fid)
	})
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

func fids(chunks []meta.Chunk) []string {
	out := make([]string, len(chunks))
	for i, ch := range chunks {
		out[i] = ch.Fid
	}
	return out
}

func sizeOf(chunks []meta.Chunk) int64 {
	var n int64
	for _, ch := range chunks {
		n += ch.Size
	}
	return n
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
