package objects

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"time"

	"github.com/aahemm/SoloS3/internal/meta"
	"github.com/aahemm/SoloS3/internal/weed"
)

var ErrSameObject = errors.New("copy onto itself")

// CopyInput is one CopyObject call. Header values are filled in by the HTTP
// layer. ReplaceMetadata and ReplaceTags decide whether those values replace
// the source. The default, COPY, keeps the source object's headers.
type CopyInput struct {
	Bucket             string
	Key                string
	SourceBucket       string
	SourceKey          string
	ReplaceMetadata    bool
	ReplaceTags        bool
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
	IfMatch            string
	IfNoneMatch        bool
	SourceIfMatch      string
	SourceIfNoneMatch  string
	SourceModified     time.Time
	SourceUnmodified   time.Time
	HasModified        bool
	HasUnmodified      bool
	ObjectSHA256       []byte
	ComputeSHA256      bool
	EchoChecksumSHA256 bool
}

// CopyResult is the committed destination object.
type CopyResult struct {
	ETag           string
	LastModified   time.Time
	ChecksumSHA256 string
}

// Copy reads the source needles and writes new ones for the destination.
// Two keys never share a file id, so deleting one cannot remove the other.
func (s *Service) Copy(ctx context.Context, in CopyInput) (CopyResult, error) {
	ok, err := s.Meta.BucketExists(ctx, in.SourceBucket)
	if err != nil {
		return CopyResult{}, err
	}
	if !ok {
		return CopyResult{}, meta.ErrNoSuchBucket
	}
	src, err := s.Meta.GetObject(ctx, in.SourceBucket, in.SourceKey)
	if err != nil {
		return CopyResult{}, err
	}
	if err := sourcePreconditions(src, in); err != nil {
		return CopyResult{}, err
	}
	same := in.SourceBucket == in.Bucket && in.SourceKey == in.Key
	if same && !in.ReplaceMetadata {
		return CopyResult{}, ErrSameObject
	}
	if !in.ReplaceMetadata {
		in.ContentType = src.ContentType
		in.ContentDisposition = src.ContentDisposition
		in.ContentEncoding = src.ContentEncoding
		in.ContentLanguage = src.ContentLanguage
		in.CacheControl = src.CacheControl
		in.Expires = src.Expires
		in.WebsiteRedirect = src.WebsiteRedirect
		in.UserMetadata = src.UserMetadata
	}
	if !in.ReplaceTags {
		in.Tags = src.Tags
	}
	chunks, err := s.Meta.Chunks(ctx, in.SourceBucket, in.SourceKey)
	if err != nil {
		return CopyResult{}, err
	}
	sha := in.ObjectSHA256
	if sha == nil && src.ChecksumSHA256 != "" && !in.ComputeSHA256 {
		sum, decErr := base64.StdEncoding.DecodeString(src.ChecksumSHA256)
		if decErr == nil && len(sum) > 0 {
			sha = sum
		}
	}
	stored, err := s.Put(ctx, Input{
		Bucket:             in.Bucket,
		Key:                in.Key,
		Body:               &needleReader{ctx: ctx, weed: s.Weed, chunks: chunks},
		ContentLength:      src.Size,
		HasLength:          true,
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
		SHA256:             sha,
		ComputeSHA256:      in.ComputeSHA256,
		EchoChecksumSHA256: in.EchoChecksumSHA256,
		IfMatch:            in.IfMatch,
		IfNoneMatch:        in.IfNoneMatch,
	})
	if err != nil {
		return CopyResult{}, err
	}
	got, err := s.Meta.GetObject(ctx, in.Bucket, in.Key)
	if err != nil {
		return CopyResult{ETag: stored.ETag, LastModified: time.Now().UTC(), ChecksumSHA256: stored.ChecksumSHA256}, nil
	}
	return CopyResult{
		ETag:           `"` + got.ETag + `"`,
		LastModified:   got.UpdatedAt,
		ChecksumSHA256: got.ChecksumSHA256,
	}, nil
}

func sourcePreconditions(src meta.Object, in CopyInput) error {
	if in.SourceIfMatch != "" && src.ETag != in.SourceIfMatch {
		return ErrPrecondition
	}
	if in.SourceIfNoneMatch == "*" || (in.SourceIfNoneMatch != "" && src.ETag == in.SourceIfNoneMatch) {
		return ErrPrecondition
	}
	modified := src.UpdatedAt.UTC().Truncate(time.Second)
	if in.HasUnmodified && modified.After(in.SourceUnmodified.UTC().Truncate(time.Second)) {
		return ErrPrecondition
	}
	if in.HasModified && !modified.After(in.SourceModified.UTC().Truncate(time.Second)) {
		return ErrPrecondition
	}
	return nil
}

type needleReader struct {
	ctx    context.Context
	weed   *weed.Client
	chunks []meta.Chunk
	idx    int
	buf    []byte
	off    int
}

func (r *needleReader) Read(p []byte) (int, error) {
	if r.off >= len(r.buf) {
		if r.idx >= len(r.chunks) {
			return 0, io.EOF
		}
		ch := r.chunks[r.idx]
		r.idx++
		body, err := r.weed.Download(r.ctx, ch.Fid)
		if err != nil {
			return 0, err
		}
		if int64(len(body)) != ch.Size {
			return 0, errors.New("needle size does not match metadata")
		}
		r.buf = body
		r.off = 0
		if ch.Size == 0 {
			return r.Read(p)
		}
	}
	n := copy(p, r.buf[r.off:])
	r.off += n
	return n, nil
}
