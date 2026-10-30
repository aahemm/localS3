package meta

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed sql/*.sql
var migrationFS embed.FS

var (
	ErrNotFound     = errors.New("object not found")
	ErrNoSuchBucket = errors.New("bucket not found")
	ErrBucketExists = errors.New("bucket exists")
	ErrCondition    = errors.New("precondition failed")
	errRetry        = errors.New("retry commit")
)

// Object is the Postgres record for one key. ETag is the hex MD5 without quotes.
type Object struct {
	Bucket             string
	Key                string
	Size               int64
	ETag               string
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
	ChecksumSHA256     string
	CreatedAt          time.Time
	UpdatedAt          time.Time
}

// Chunk is one SeaweedFS needle inside an object.
type Chunk struct {
	Index  int
	Fid    string
	Offset int64
	Size   int64
}

// Precondition is rechecked inside the commit transaction.
// IfMatch is the unquoted ETag. IfNoneMatch rejects an existing key.
type Precondition struct {
	IfMatch     string
	IfNoneMatch bool
}

type Store struct {
	pool *pgxpool.Pool
}

func Open(ctx context.Context, databaseURL string) (*Store, error) {
	pool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		return nil, err
	}
	s := &Store{pool: pool}
	if err := s.migrate(ctx); err != nil {
		pool.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() { s.pool.Close() }

func (s *Store) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }

func (s *Store) migrate(ctx context.Context) error {
	sqlBytes, err := migrationFS.ReadFile("sql/001_put_object.sql")
	if err != nil {
		return err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version INT PRIMARY KEY,
		applied_at TIMESTAMPTZ NOT NULL DEFAULT now()
	)`); err != nil {
		return err
	}
	var n int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM schema_migrations WHERE version = 1`).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		if _, err := tx.Exec(ctx, string(sqlBytes)); err != nil {
			return fmt.Errorf("migrate: %w", err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO schema_migrations (version) VALUES (1)`); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// Reset removes every row. Tests use it between cases.
func (s *Store) Reset(ctx context.Context) error {
	_, err := s.pool.Exec(ctx, `TRUNCATE buckets, pending_blobs, garbage_blobs CASCADE`)
	return err
}

func (s *Store) CreateBucket(ctx context.Context, name string) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO buckets (name) VALUES ($1)`, name)
	if err != nil {
		var pe *pgconn.PgError
		if errors.As(err, &pe) && pe.Code == "23505" {
			return ErrBucketExists
		}
		return err
	}
	return nil
}

func (s *Store) BucketExists(ctx context.Context, name string) (bool, error) {
	var ok bool
	err := s.pool.QueryRow(ctx, `SELECT true FROM buckets WHERE name = $1`, name).Scan(&ok)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// Chunks returns the needles of an object in index order.
func (s *Store) Chunks(ctx context.Context, bucket, key string) ([]Chunk, error) {
	rows, err := s.pool.Query(ctx, `SELECT idx, fid, byte_offset, size FROM chunks WHERE bucket = $1 AND key = $2 ORDER BY idx`, bucket, key)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Chunk
	for rows.Next() {
		var ch Chunk
		if err := rows.Scan(&ch.Index, &ch.Fid, &ch.Offset, &ch.Size); err != nil {
			return nil, err
		}
		out = append(out, ch)
	}
	return out, rows.Err()
}

func (s *Store) GetObject(ctx context.Context, bucket, key string) (Object, error) {
	row := s.pool.QueryRow(ctx, objectSelect+` WHERE bucket = $1 AND key = $2`, bucket, key)
	obj, err := scanObject(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return Object{}, ErrNotFound
	}
	return obj, err
}

func (s *Store) InsertPending(ctx context.Context, fid string) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO pending_blobs (fid) VALUES ($1) ON CONFLICT (fid) DO NOTHING`, fid)
	return err
}

func (s *Store) DeletePending(ctx context.Context, fids []string) error {
	if len(fids) == 0 {
		return nil
	}
	_, err := s.pool.Exec(ctx, `DELETE FROM pending_blobs WHERE fid = ANY($1)`, fids)
	return err
}

func (s *Store) RecordGarbage(ctx context.Context, fids []string) error {
	for _, fid := range fids {
		if fid == "" {
			continue
		}
		if _, err := s.pool.Exec(ctx, `INSERT INTO garbage_blobs (fid) VALUES ($1) ON CONFLICT (fid) DO NOTHING`, fid); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) ForgetGarbage(ctx context.Context, fids []string) error {
	if len(fids) == 0 {
		return nil
	}
	_, err := s.pool.Exec(ctx, `DELETE FROM garbage_blobs WHERE fid = ANY($1)`, fids)
	return err
}

// ExpiredPending returns file ids uploaded but never committed before cutoff.
func (s *Store) ExpiredPending(ctx context.Context, cutoff time.Time, limit int) ([]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT fid FROM pending_blobs WHERE created_at < $1 ORDER BY created_at LIMIT $2`, cutoff, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return collectFids(rows)
}

// Garbage returns file ids waiting for a volume DELETE.
func (s *Store) Garbage(ctx context.Context, limit int) ([]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT fid FROM garbage_blobs ORDER BY created_at LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return collectFids(rows)
}

// CommitPut writes the object row and its chunk list in one transaction.
// It returns file ids that the previous version of this key used.
// ErrCondition means a precondition failed at commit time.
// Two unconditional puts of a new key retry so the last commit wins.
func (s *Store) CommitPut(ctx context.Context, obj Object, chunks []Chunk, pre Precondition) ([]string, error) {
	var last error
	for attempt := 0; attempt < 3; attempt++ {
		garbage, err := s.commitPut(ctx, obj, chunks, pre)
		if errors.Is(err, errRetry) {
			last = err
			continue
		}
		return garbage, err
	}
	return nil, last
}

func (s *Store) commitPut(ctx context.Context, obj Object, chunks []Chunk, pre Precondition) ([]string, error) {
	if obj.UserMetadata == nil {
		obj.UserMetadata = map[string]string{}
	}
	if obj.Tags == nil {
		obj.Tags = map[string]string{}
	}
	metaJSON, err := json.Marshal(obj.UserMetadata)
	if err != nil {
		return nil, err
	}
	tagsJSON, err := json.Marshal(obj.Tags)
	if err != nil {
		return nil, err
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)

	var bucketOK bool
	err = tx.QueryRow(ctx, `SELECT true FROM buckets WHERE name = $1`, obj.Bucket).Scan(&bucketOK)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNoSuchBucket
	}
	if err != nil {
		return nil, err
	}

	var currentETag string
	err = tx.QueryRow(ctx, `SELECT etag FROM objects WHERE bucket = $1 AND key = $2 FOR UPDATE`, obj.Bucket, obj.Key).Scan(&currentETag)
	exists := err == nil
	if errors.Is(err, pgx.ErrNoRows) {
		exists = false
		err = nil
	}
	if err != nil {
		return nil, err
	}
	if pre.IfNoneMatch && exists {
		return nil, ErrCondition
	}
	if pre.IfMatch != "" && (!exists || currentETag != pre.IfMatch) {
		return nil, ErrCondition
	}

	if exists {
		if _, err := tx.Exec(ctx, `UPDATE objects SET
			size = $3, etag = $4, content_type = $5,
			content_disposition = $6, content_encoding = $7, content_language = $8,
			cache_control = $9, expires = $10, website_redirect = $11,
			storage_class = $12, user_metadata = $13::jsonb, tags = $14::jsonb,
			checksum_sha256 = $15, updated_at = now()
			WHERE bucket = $1 AND key = $2`,
			obj.Bucket, obj.Key, obj.Size, obj.ETag, obj.ContentType,
			obj.ContentDisposition, obj.ContentEncoding, obj.ContentLanguage,
			obj.CacheControl, obj.Expires, obj.WebsiteRedirect,
			obj.StorageClass, string(metaJSON), string(tagsJSON), obj.ChecksumSHA256,
		); err != nil {
			return nil, err
		}
	} else {
		if _, err := tx.Exec(ctx, `INSERT INTO objects (
			bucket, key, size, etag, content_type,
			content_disposition, content_encoding, content_language,
			cache_control, expires, website_redirect,
			storage_class, user_metadata, tags, checksum_sha256
		) VALUES (
			$1, $2, $3, $4, $5,
			$6, $7, $8,
			$9, $10, $11,
			$12, $13::jsonb, $14::jsonb, $15
		)`,
			obj.Bucket, obj.Key, obj.Size, obj.ETag, obj.ContentType,
			obj.ContentDisposition, obj.ContentEncoding, obj.ContentLanguage,
			obj.CacheControl, obj.Expires, obj.WebsiteRedirect,
			obj.StorageClass, string(metaJSON), string(tagsJSON), obj.ChecksumSHA256,
		); err != nil {
			var pe *pgconn.PgError
			if errors.As(err, &pe) && pe.Code == "23505" {
				if pre.IfNoneMatch || pre.IfMatch != "" {
					return nil, ErrCondition
				}
				return nil, errRetry
			}
			return nil, err
		}
	}

	rows, err := tx.Query(ctx, `DELETE FROM chunks WHERE bucket = $1 AND key = $2 RETURNING fid`, obj.Bucket, obj.Key)
	if err != nil {
		return nil, err
	}
	old, err := collectFids(rows)
	rows.Close()
	if err != nil {
		return nil, err
	}
	for _, fid := range old {
		if _, err := tx.Exec(ctx, `INSERT INTO garbage_blobs (fid) VALUES ($1) ON CONFLICT (fid) DO NOTHING`, fid); err != nil {
			return nil, err
		}
	}

	for _, ch := range chunks {
		if _, err := tx.Exec(ctx, `INSERT INTO chunks (bucket, key, idx, fid, byte_offset, size) VALUES ($1, $2, $3, $4, $5, $6)`,
			obj.Bucket, obj.Key, ch.Index, ch.Fid, ch.Offset, ch.Size); err != nil {
			return nil, err
		}
	}
	if len(chunks) > 0 {
		fids := make([]string, len(chunks))
		for i, ch := range chunks {
			fids[i] = ch.Fid
		}
		if _, err := tx.Exec(ctx, `DELETE FROM pending_blobs WHERE fid = ANY($1)`, fids); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return old, nil
}

const objectSelect = `SELECT bucket, key, size, etag, content_type,
	content_disposition, content_encoding, content_language,
	cache_control, expires, website_redirect, storage_class,
	user_metadata, tags, checksum_sha256, created_at, updated_at
	FROM objects`

func scanObject(row pgx.Row) (Object, error) {
	var obj Object
	var meta, tags []byte
	err := row.Scan(
		&obj.Bucket, &obj.Key, &obj.Size, &obj.ETag, &obj.ContentType,
		&obj.ContentDisposition, &obj.ContentEncoding, &obj.ContentLanguage,
		&obj.CacheControl, &obj.Expires, &obj.WebsiteRedirect, &obj.StorageClass,
		&meta, &tags, &obj.ChecksumSHA256, &obj.CreatedAt, &obj.UpdatedAt,
	)
	if err != nil {
		return Object{}, err
	}
	obj.UserMetadata = map[string]string{}
	obj.Tags = map[string]string{}
	if len(meta) > 0 {
		if err := json.Unmarshal(meta, &obj.UserMetadata); err != nil {
			return Object{}, err
		}
	}
	if len(tags) > 0 {
		if err := json.Unmarshal(tags, &obj.Tags); err != nil {
			return Object{}, err
		}
	}
	return obj, nil
}

func collectFids(rows pgx.Rows) ([]string, error) {
	var out []string
	for rows.Next() {
		var fid string
		if err := rows.Scan(&fid); err != nil {
			return nil, err
		}
		out = append(out, fid)
	}
	return out, rows.Err()
}
