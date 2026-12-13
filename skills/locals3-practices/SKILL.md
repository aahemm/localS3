---
name: locals3-practices
description: Code practices for the LocalS3 repository. Use when editing LocalS3, adding an S3 operation, changing filesystem storage, SigV4, configuration, or tests.
---

# LocalS3 code practices

LocalS3 is a path-style S3 server. Every bucket, object's bytes, and object's
metadata live on the local filesystem under one data directory. There is no
database and no external object store.

## Layout

| Package | Owns |
|---|---|
| `cmd/locals3` | Process wiring: env, listen, sweep loop, shutdown |
| `internal/config` | Environment variables. `FromEnv` is the only reader |
| `internal/sigv4` | Signature Version 4. No S3 status codes |
| `internal/s3` | HTTP: routing, auth mapping, header checks, XML errors |
| `internal/objects` | Put/Get/Copy logic: streaming, checksums, conditionals, sweep |
| `internal/store` | Local filesystem: buckets, blobs, JSON records, flocks, sweep |

Keep that split. Signature math stays in `sigv4`. S3 status codes stay in `s3`.
A filesystem operation stays in `store`.

## Invariants

- Addressing is path-style: `PUT /bucket`, `PUT /bucket/key`, `GET /bucket/key`.
  Bucket names cannot contain `_`, so `GET /_local/healthz` is the health route.
- A bucket exists only when its `.lock` file exists. It is created with
  `O_EXCL` and never renamed or deleted.
- An object record is visible only after `Store.Publish` renames it into place.
  The `200` and the quoted ETag are written after that rename and its fsync.
- The S3 ETag is the hex MD5 of the whole body. The record stores it without
  quotes.
- Publication order is fixed: scratch file renamed to a version-unique `.blob`
  first, then the record renamed over the key's record. A reader that saw the
  old record opens the old blob; a reader that saw the new record opens the new
  blob. Never reverse this order or delete a blob a record may name.
- Keys are hashed to file names (`sha256(key)`), so arbitrary S3 keys map to
  flat, safe names. Do not build paths from raw keys.
- `CopyObject` writes a new blob for the destination; two keys never share a
  file.
- `CopyObject` is `PUT` with `x-amz-copy-source`. `x-amz-metadata-directive`
  and `x-amz-tagging-directive` default to `COPY`. On `COPY`, content type, the
  other stored headers, user metadata, website redirect, and tags come from the
  source object. The same headers on the request are ignored. `REPLACE` stores
  the request headers. A copy onto the same key requires metadata `REPLACE`.
  Source `x-amz-copy-source-if-*` headers are preconditions on the source.
- `GetObject` evaluates conditionals in RFC 7232 order: `If-Match`, then
  `If-Unmodified-Since` when no `If-Match`, then `If-None-Match`, then
  `If-Modified-Since` when no `If-None-Match`. A satisfied
  `If-None-Match`/`If-Modified-Since` is `304 Not Modified`, not an error.
  `Range` reads are `501`.
- Unsupported S3 behavior is rejected with an S3 error. A header the server
  cannot honor is a `4xx` or `501`, with an XML body. Silent acceptance is a
  bug.
- There is one access key. A duplicate `CreateBucket` is
  `409 BucketAlreadyOwnedByYou`.
- `us-east-1` rejects any `LocationConstraint`. Any other region accepts only a
  constraint equal to `REGION`.
- Query parameter `x-id` is ignored. Any other query key that does not start
  with `x-amz-` is `501`. Presigned auth uses `x-amz-*` query keys, so those
  stay allowed.
- `STREAMING-*` payload hashes and `aws-chunked` bodies are `501`. Checksums
  other than MD5 and SHA256 are rejected. The operations this server implements
  are CreateBucket, PutObject, CopyObject, and GetObject.

## Adding an S3 operation

1. Route it in `Handler.ServeHTTP`. Call `authorize` before any filesystem read.
2. Parse and reject unsupported headers in `internal/s3`. Map `sigv4` sentinels
   with the existing `authorize` switch.
3. Do the work in `objects` or `store`. Return a sentinel (`ErrNoSuchBucket`,
   `ErrBucketExists`, `ErrPrecondition`, `ErrBadDigest`, …). The HTTP layer
   translates it.
4. Write the success response only after the state the client is allowed to see
   is committed.
5. Log the underlying error for a `500`. The XML body stays `InternalError` and
   does not include the Go error.
6. Extend `server_test.go` with a signed request. When the AWS SDK for Go can
   express the call, extend `e2e_aws_test.go` too. Set `UsePathStyle` and
   `RequestChecksumCalculationWhenRequired` so the client sends a raw body.

## Errors and time

- XML shape is `Error/Code`, `Message`, `Resource`, `RequestId`. Escape the
  text.
- Compare signatures with `subtle.ConstantTimeCompare`.
- Header auth is valid while `X-Amz-Date` is within 15 minutes of the server
  clock. `authorize` passes that window to `sigv4.Verify`. A presigned URL is
  valid from `X-Amz-Date` (at most 15 minutes in the future) until `X-Amz-Date`
  plus `X-Amz-Expires`. `X-Amz-Expires` is an integer from 1 through 604800. Do
  not apply the 15-minute window to how old a presigned `X-Amz-Date` is.
- Header auth must send `x-amz-content-sha256`. A presigned URL that omits it
  is `UNSIGNED-PAYLOAD`, which is what `Verify` uses when the query has no
  hash. Do not require the header on query auth.
- The sweeper runs once a minute. It removes `.tmp-*` files and `.blob` files
  that no record names, both older than the orphan TTL (24 hours). It holds the
  bucket's exclusive `flock` while it runs, so it cannot race a publish or a
  reader. A record that cannot be read counts as referenced: never delete bytes
  on the strength of an unreadable record.

## Storage

`store.Open` resolves `DATA_DIR`, creates it, and ensures `buckets/` exists.
`CreateBucket` makes `buckets/<bucket>/objects/` and creates `.lock` with
`O_EXCL`. `Publish` takes the exclusive lock, re-checks the precondition,
renames the scratch file to a `.blob`, fsyncs it, writes the record to a temp
file, fsyncs it, renames it into place, and fsyncs the directory. All
publication steps happen under that one lock.

## Tests

- `go test ./...` needs no external services. Each test opens its own temporary
  data directory.
- Assert stored bytes through the store (`OpenObject`) when a test claims the
  body was stored.
- The published SigV4 vector in `sigv4_test.go` stays. A signature change that
  fails it is a break.
- The module is Go 1.22 because the Dockerfile builds with `golang:1.22`. A
  dependency that requires a newer Go has to stay out.

## Configuration

Add an environment variable only in `config.FromEnv`, then document it in
`docs/setup.md`. `ACCESS_KEY` and `SECRET_KEY` have no default.

`MaxPutObjectBytes` (5 GiB), the orphan TTL, the sweep interval, the body read
buffer, and the SigV4 skew are constants. Document a new constant next to the
env table in `docs/setup.md` so it is not mistaken for an environment variable.

## Style

Run `gofmt` on edited Go files. Keep comments on the decision a reader cannot
see from the next line: why a file exists, why a header is rejected, why a
query key is ignored. Match the names already in the package. Leave
virtual-hosted bucket DNS and unrequested S3 operations unimplemented.
