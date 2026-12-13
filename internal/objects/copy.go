package objects

import (
	"encoding/base64"
	"errors"
	"time"

	"github.com/aahemm/localS3/internal/store"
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

// Copy reads the source object's bytes from the local store and stores them
// as a new version of the destination. The destination gets its own blob, so
// the two keys never share a file; deleting or overwriting one cannot change
// what a reader of the other sees. The source handle is opened under the
// source bucket's lock and stays valid while Put runs, because publishing
// never deletes a blob.
func (s *Service) Copy(in CopyInput) (CopyResult, error) {
	src, body, err := s.Store.OpenObject(in.SourceBucket, in.SourceKey)
	if err != nil {
		return CopyResult{}, err
	}
	defer body.Close()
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
	sha := in.ObjectSHA256
	if sha == nil && src.ChecksumSHA256 != "" && !in.ComputeSHA256 {
		sum, decErr := base64.StdEncoding.DecodeString(src.ChecksumSHA256)
		if decErr == nil && len(sum) > 0 {
			sha = sum
		}
	}
	stored, err := s.Put(Input{
		Bucket:             in.Bucket,
		Key:                in.Key,
		Body:               body,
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
	got, err := s.Store.Object(in.Bucket, in.Key)
	if err != nil {
		return CopyResult{ETag: stored.ETag, LastModified: time.Now().UTC(), ChecksumSHA256: stored.ChecksumSHA256}, nil
	}
	return CopyResult{
		ETag:           `"` + got.ETag + `"`,
		LastModified:   got.UpdatedAt,
		ChecksumSHA256: got.ChecksumSHA256,
	}, nil
}

func sourcePreconditions(src store.Object, in CopyInput) error {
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
