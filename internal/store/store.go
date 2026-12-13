// Package store keeps LocalS3 buckets, object bytes, and object metadata on
// the local filesystem. There is no database and no object server: a bucket
// is a directory, an object is one blob file plus one JSON record next to it.
//
// Layout under the data directory:
//
//	buckets/<bucket>/
//	  objects/
//	    .lock                       bucket marker and flock anchor
//	    <sha256(key)>.json           the object record; one per key
//	    <sha256(key)>.<rand>.blob    one stored version of the bytes
//	    .tmp-*                       upload scratch, renamed into place
//
// Publication is one rename. The bytes are renamed in first under a
// version-unique name, then the record rename swaps the key to that version.
// A reader that saw the old record opens the old blob; a reader that saw the
// new record opens the new blob. No reader can see a record paired with
// bytes it does not name.
package store

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

var (
	ErrNotFound     = errors.New("object not found")
	ErrNoSuchBucket = errors.New("bucket not found")
	ErrBucketExists = errors.New("bucket exists")
	ErrCondition    = errors.New("precondition failed")
)

// Object is the metadata record for one key. ETag is the hex MD5 without
// quotes. File is the blob name the record currently names.
type Object struct {
	Key                string            `json:"key"`
	File               string            `json:"file"`
	Size               int64             `json:"size"`
	ETag               string            `json:"etag"`
	ContentType        string            `json:"content_type"`
	ContentDisposition string            `json:"content_disposition"`
	ContentEncoding    string            `json:"content_encoding"`
	ContentLanguage    string            `json:"content_language"`
	CacheControl       string            `json:"cache_control"`
	Expires            string            `json:"expires"`
	WebsiteRedirect    string            `json:"website_redirect"`
	StorageClass       string            `json:"storage_class"`
	UserMetadata       map[string]string `json:"user_metadata"`
	Tags               map[string]string `json:"tags"`
	ChecksumSHA256     string            `json:"checksum_sha256"`
	CreatedAt          time.Time         `json:"created_at"`
	UpdatedAt          time.Time         `json:"updated_at"`
}

// Precondition is rechecked inside the publish lock.
// IfMatch is the unquoted ETag. IfNoneMatch rejects an existing key.
type Precondition struct {
	IfMatch     string
	IfNoneMatch bool
}

// Store is the object store rooted at one data directory.
type Store struct {
	Root string
}

// Open prepares the data directory and returns a store on it.
func Open(root string) (*Store, error) {
	if root == "" {
		return nil, errors.New("empty data directory")
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Join(abs, "buckets"), 0o755); err != nil {
		return nil, err
	}
	return &Store{Root: abs}, nil
}

// Ping reports whether the data directory is present and writable.
// The health endpoint answers on it.
func (s *Store) Ping() error {
	probe := filepath.Join(s.Root, ".healthz")
	if err := os.WriteFile(probe, nil, 0o644); err != nil {
		return err
	}
	return os.Remove(probe)
}

func (s *Store) bucketDir(bucket string) string {
	return filepath.Join(s.Root, "buckets", bucket)
}

func (s *Store) objectDir(bucket string) string {
	return filepath.Join(s.bucketDir(bucket), "objects")
}

func (s *Store) lockPath(bucket string) string {
	return filepath.Join(s.objectDir(bucket), ".lock")
}

// safeBucket rejects names that could escape the data directory. The HTTP
// layer applies the full S3 bucket-name rules; this is the store's own guard,
// because a bad name here is a path, not just a string.
func safeBucket(name string) bool {
	if name == "" || name == "." || name == ".." {
		return false
	}
	if strings.ContainsAny(name, `/\`) {
		return false
	}
	return !strings.ContainsRune(name, 0)
}

// objectName is the on-disk name shared by a key's record and blobs.
// Hashing the key keeps every file name flat and safe: S3 keys may contain
// slashes, dot segments, and bytes that no file name should hold.
func objectName(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}

func (s *Store) recordPath(bucket, key string) string {
	return filepath.Join(s.objectDir(bucket), objectName(key)+".json")
}

// lockFile is a held bucket lock. unlock releases it.
type lockFile struct{ f *os.File }

func (s *Store) lock(bucket string, exclusive bool) (*lockFile, error) {
	if !safeBucket(bucket) {
		return nil, ErrNoSuchBucket
	}
	f, err := os.OpenFile(s.lockPath(bucket), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ErrNoSuchBucket
		}
		return nil, err
	}
	how := syscall.LOCK_SH
	if exclusive {
		how = syscall.LOCK_EX
	}
	if err := syscall.Flock(int(f.Fd()), how); err != nil {
		f.Close()
		return nil, err
	}
	return &lockFile{f: f}, nil
}

func (l *lockFile) unlock() {
	if l == nil || l.f == nil {
		return
	}
	_ = syscall.Flock(int(l.f.Fd()), syscall.LOCK_UN)
	_ = l.f.Close()
}

// CreateBucket makes the bucket directory and claims it. The .lock file is
// created with O_EXCL, so exactly one caller wins even under concurrency.
// A create that stopped between the two steps is finished, not reported.
func (s *Store) CreateBucket(bucket string) error {
	if !safeBucket(bucket) {
		return errors.New("invalid bucket name")
	}
	if err := os.MkdirAll(s.objectDir(bucket), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(s.lockPath(bucket), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o644)
	if errors.Is(err, os.ErrExist) {
		return ErrBucketExists
	}
	if err != nil {
		return err
	}
	return f.Close()
}

// BucketExists reports whether the bucket's lock file is present. That file
// is the marker: it is created once, never renamed or deleted.
func (s *Store) BucketExists(bucket string) (bool, error) {
	if !safeBucket(bucket) {
		return false, nil
	}
	_, err := os.Stat(s.lockPath(bucket))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// Object returns the record for a key without locking. Callers use it for
// advisory checks; Publish re-checks everything under the lock.
func (s *Store) Object(bucket, key string) (Object, error) {
	ok, err := s.BucketExists(bucket)
	if err != nil {
		return Object{}, err
	}
	if !ok {
		return Object{}, ErrNoSuchBucket
	}
	return s.readRecord(bucket, key)
}

// OpenObject returns the record for a key and an open handle on its bytes.
// Both are read under the bucket's shared lock, so a concurrent publish
// cannot swap the record for one version while the handle is opened on
// another. The handle stays valid after the lock is released: publishing
// never deletes a blob, and the sweeper only removes blobs older than the
// orphan TTL while it holds the exclusive lock.
func (s *Store) OpenObject(bucket, key string) (Object, *os.File, error) {
	lk, err := s.lock(bucket, false)
	if err != nil {
		return Object{}, nil, err
	}
	defer lk.unlock()
	obj, err := s.readRecord(bucket, key)
	if err != nil {
		return Object{}, nil, err
	}
	f, err := os.Open(filepath.Join(s.objectDir(bucket), obj.File))
	if err != nil {
		return Object{}, nil, fmt.Errorf("open blob %s: %w", obj.File, err)
	}
	return obj, f, nil
}

func (s *Store) readRecord(bucket, key string) (Object, error) {
	data, err := os.ReadFile(s.recordPath(bucket, key))
	if errors.Is(err, os.ErrNotExist) {
		return Object{}, ErrNotFound
	}
	if err != nil {
		return Object{}, err
	}
	var obj Object
	if err := json.Unmarshal(data, &obj); err != nil {
		return Object{}, fmt.Errorf("record for %q: %w", key, err)
	}
	return obj, nil
}

// TempFile creates an upload scratch file inside the bucket's object
// directory. Writing through the same directory is what makes the final
// rename atomic. The caller owns the file and its name until Publish.
func (s *Store) TempFile(bucket string) (*os.File, error) {
	if !safeBucket(bucket) {
		return nil, ErrNoSuchBucket
	}
	f, err := os.CreateTemp(s.objectDir(bucket), ".tmp-")
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ErrNoSuchBucket
		}
		return nil, err
	}
	return f, nil
}

// Publish makes an uploaded scratch file the key's current version. It takes
// the bucket's exclusive lock, re-checks the precondition, renames the bytes
// in under a version-unique name, and then replaces the record. The record
// rename is the publication point: until it lands, readers keep seeing the
// previous version, and a crash leaves the new blob orphaned for the sweeper.
// The scratch file must already be fsynced; Publish fsyncs the record and
// the directory so a success survives power loss.
func (s *Store) Publish(bucket, key, scratch string, obj Object, pre Precondition) error {
	lk, err := s.lock(bucket, true)
	if err != nil {
		return err
	}
	defer lk.unlock()
	dir := s.objectDir(bucket)

	cur, curErr := s.readRecord(bucket, key)
	exists := curErr == nil
	if !exists && !errors.Is(curErr, ErrNotFound) {
		return curErr
	}
	if pre.IfNoneMatch && exists {
		return ErrCondition
	}
	if pre.IfMatch != "" && (!exists || cur.ETag != pre.IfMatch) {
		return ErrCondition
	}

	now := time.Now().UTC()
	obj.Key = key
	obj.CreatedAt = now
	if exists {
		obj.CreatedAt = cur.CreatedAt
	}
	obj.UpdatedAt = now
	obj.File = objectName(key) + "." + randHex() + ".blob"

	if err := os.Rename(scratch, filepath.Join(dir, obj.File)); err != nil {
		return err
	}
	data, err := json.Marshal(obj)
	if err != nil {
		return err
	}
	rec, err := os.CreateTemp(dir, ".tmp-")
	if err != nil {
		return err
	}
	name := rec.Name()
	_, werr := rec.Write(append(data, '\n'))
	serr := rec.Sync()
	cerr := rec.Close()
	if werr != nil {
		_ = os.Remove(name)
		return werr
	}
	if serr != nil {
		_ = os.Remove(name)
		return serr
	}
	if cerr != nil {
		_ = os.Remove(name)
		return cerr
	}
	if err := os.Rename(name, s.recordPath(bucket, key)); err != nil {
		_ = os.Remove(name)
		return err
	}
	return syncDir(dir)
}

// Sweep removes upload scratch files and unreferenced blobs older than ttl.
// A blob is unreferenced when no record names it: an upload that crashed
// between its blob rename and its record rename, or the previous version of
// a key that has since been overwritten. The age limit keeps a blob that a
// publish is still naming into a record, and keeps readers that opened a
// superseded blob moments ago safe: the sweeper holds the bucket's exclusive
// lock, and no reader holds one while it runs.
func (s *Store) Sweep(ttl time.Duration, now time.Time) error {
	if ttl <= 0 {
		ttl = 24 * time.Hour
	}
	buckets, err := os.ReadDir(filepath.Join(s.Root, "buckets"))
	if err != nil {
		return err
	}
	for _, entry := range buckets {
		if !entry.IsDir() {
			continue
		}
		bucket := entry.Name()
		dir := s.objectDir(bucket)
		lk, err := s.lock(bucket, true)
		if err != nil {
			continue // a half-created bucket is not worth failing a sweep over
		}
		files, err := os.ReadDir(dir)
		if err != nil {
			lk.unlock()
			return err
		}
		var sweepErr error
		for _, f := range files {
			info, err := f.Info()
			if err != nil || info.IsDir() {
				continue
			}
			name := f.Name()
			switch {
			case strings.HasPrefix(name, ".tmp-"):
				if now.Sub(info.ModTime()) > ttl {
					if err := os.Remove(filepath.Join(dir, name)); err != nil && sweepErr == nil {
						sweepErr = err
					}
				}
			case strings.HasSuffix(name, ".blob"):
				if now.Sub(info.ModTime()) <= ttl {
					continue
				}
				referenced, err := s.blobReferenced(dir, name)
				if err == nil && !referenced {
					if err := os.Remove(filepath.Join(dir, name)); err != nil && sweepErr == nil {
						sweepErr = err
					}
				}
			}
		}
		lk.unlock()
		if sweepErr != nil {
			return sweepErr
		}
	}
	return nil
}

// blobReferenced reports whether the key's record names this blob. A record
// that cannot be read counts as referenced: an unreadable record is never a
// reason to delete bytes.
func (s *Store) blobReferenced(dir, blob string) (bool, error) {
	if len(blob) < len(objectName("x"))+2 || !strings.HasSuffix(blob, ".blob") {
		return true, errors.New("bad blob name")
	}
	data, err := os.ReadFile(filepath.Join(dir, blob[:64]+".json"))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return true, err
	}
	var obj Object
	if err := json.Unmarshal(data, &obj); err != nil {
		return true, err
	}
	return obj.File == blob, nil
}

func syncDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

func randHex() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}
