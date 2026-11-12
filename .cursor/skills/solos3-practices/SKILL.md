---
name: solos3-practices
description: Code practices for the SoloS3 repository. Use when editing SoloS3, adding an S3 operation, changing Postgres metadata, SeaweedFS volume uploads, SigV4, configuration, or tests.
---

# SoloS3 code practices

SoloS3 is a path-style S3 server. Object bytes live on SeaweedFS volume servers. Object records live in Postgres. The SeaweedFS filer is not part of this design.

## Layout

| Package | Owns |
|---|---|
| `cmd/solos3` | Process wiring: env, listen, sweep loop, shutdown |
| `internal/config` | Environment variables. `FromEnv` is the only reader |
| `internal/sigv4` | Signature Version 4. No S3 status codes |
| `internal/s3` | HTTP: routing, auth mapping, header checks, XML errors |
| `internal/objects` | Put transaction: chunking, checksums, commit, sweep |
| `internal/meta` | Postgres. Schema is `internal/meta/sql/001_put_object.sql` |
| `internal/weed` | Master assign/lookup and volume PUT/DELETE |
| `internal/testutil` | A private test DSN. It must not import `meta` |

Keep that split. Signature math stays in `sigv4`. S3 status codes stay in `s3`. A volume call stays in `weed`.

## Invariants

- Addressing is path-style: `PUT /bucket` and `PUT /bucket/key`. Bucket names cannot contain `_`, so `GET /_solo/healthz` is the health route.
- An object row exists only after the Postgres commit. The `200` and the quoted ETag are written after that commit.
- The S3 ETag is the hex MD5 of the whole body. Postgres stores it without quotes. The volume needle's own etag is unrelated.
- Each chunk is one needle. The file id is inserted into `pending_blobs` before the volume PUT. Replaced file ids move to `garbage_blobs` in the same transaction that publishes the new object. A chunk-state column does not replace those tables: pending needles exist before any object row, and garbage must survive a later overwrite of `(bucket, key, idx)`.
- `objects.bucket` references `buckets(name)` with no `ON DELETE CASCADE`. `chunks` references `objects` with `ON DELETE CASCADE`.
- String columns are `TEXT`. Key columns use `COLLATE "C"`.
- One SeaweedFS collection per bucket. The collection name is the bucket name. Replication is the string passed to `/dir/assign`. The master places replicas. `CopyObject` is separate: it reads the source needles and writes new ones, so two keys do not share a file id.
- `CopyObject` is `PUT` with `x-amz-copy-source`. `x-amz-metadata-directive` and `x-amz-tagging-directive` default to `COPY`. On `COPY`, content type, the other stored headers, user metadata, website redirect, and tags come from the source object. The same headers on the request are ignored. `REPLACE` stores the request headers. A copy onto the same key requires metadata `REPLACE`. Source `x-amz-copy-source-if-*` headers are preconditions on the source.
- Unsupported S3 behavior is rejected with an S3 error. A header the server cannot honor is a `4xx` or `501`, with an XML body. Silent acceptance is a bug.
- There is one access key. A duplicate `CreateBucket` is `409 BucketAlreadyOwnedByYou`.
- `us-east-1` rejects any `LocationConstraint`. Any other region accepts only a constraint equal to `REGION`.
- Query parameter `x-id` is ignored. Any other query key that does not start with `x-amz-` is `501`. Presigned auth uses `x-amz-*` query keys, so those stay allowed.
- `STREAMING-*` payload hashes and `aws-chunked` bodies are `501`. Checksums other than MD5 and SHA256 are rejected. The operations this server implements are CreateBucket, PutObject, and CopyObject.

## Adding an S3 operation

1. Route it in `Handler.ServeHTTP`. Call `authorize` before any read of Postgres or SeaweedFS.
2. Parse and reject unsupported headers in `internal/s3`. Map `sigv4` sentinels with the existing `authorize` switch.
3. Do the work in `objects` or `meta`. Return a sentinel (`ErrNoSuchBucket`, `ErrBucketExists`, `ErrPrecondition`, `ErrBadDigest`, …). The HTTP layer translates it.
4. Write the success response only after the state the client is allowed to see is committed.
5. Log the underlying error for a `500`. The XML body stays `InternalError` and does not include the Go error.
6. Extend `server_test.go` with a signed request. When the AWS SDK for Go can express the call, extend `e2e_aws_test.go` too. Set `UsePathStyle` and `RequestChecksumCalculationWhenRequired` so the client sends a raw body.

## Errors and time

- XML shape is `Error/Code`, `Message`, `Resource`, `RequestId`. Escape the text.
- Compare signatures with `subtle.ConstantTimeCompare`.
- Header auth is valid while `X-Amz-Date` is within 15 minutes of the server clock. `authorize` passes that window to `sigv4.Verify`. A presigned URL is valid from `X-Amz-Date` (at most 15 minutes in the future) until `X-Amz-Date` plus `X-Amz-Expires`. `X-Amz-Expires` is an integer from 1 through 604800. Do not apply the 15-minute window to how old a presigned `X-Amz-Date` is.
- Header auth must send `x-amz-content-sha256`. A presigned URL that omits it is `UNSIGNED-PAYLOAD`, which is what `Verify` uses when the query has no hash. Do not require the header on query auth.
- Needle deletes that run after commit use a detached context. A canceled request must still be able to delete garbage.
- The sweeper runs once a minute. It claims expired `pending_blobs` rows (24 hours, `PendingTTL`) by moving them to `garbage_blobs`, then volume-deletes a garbage file id only while that row is locked and neither `chunks` nor `pending_blobs` references it. `CommitPut` publishes a file id only when its pending row is still there, and clears a garbage mark for that id in the same transaction. A swept file id is not published. A published file id is not deleted.

## Schema

`migrate` applies `sql/001_put_object.sql` once, when `schema_migrations` has no version `1`. A new `sql/002_*.sql` file does nothing until `migrate` records a new version and runs that file. Tests call `Store.Reset`, which truncates `buckets`, `pending_blobs`, and `garbage_blobs` with `CASCADE`.

## Tests

- `go test ./...` needs Postgres at `postgres://solo:solo@127.0.0.1:5432/solo?sslmode=disable`. `testutil.DSN` creates a private database. Use a distinct name per test binary concern (`solos3_http`, `solos3_aws`, …).
- Volume servers in tests are `weed.NewFake`. Assert the needle bytes through `Fake.Blob` when the test claims the body was stored.
- The published SigV4 vector in `sigv4_test.go` stays. A signature change that fails it is a break.
- The module is Go 1.22 because the Dockerfile builds with `golang:1.22`. A dependency that requires a newer Go has to stay out.

## Configuration

Add an environment variable only in `config.FromEnv`, then document it in `docs/setup.md`. `CHUNK_BYTES` must be a positive integer. `WEED_USE_PUBLIC_URL` is on only when the value is `true`. `ACCESS_KEY`, `SECRET_KEY`, `DATABASE_URL`, and `WEED_MASTER` have no default.

`MaxPutObjectBytes` (5 GiB), `PendingTTL`, the sweep interval, and the SigV4 skew are constants. Document a new constant next to the env table in `docs/setup.md` so it is not mistaken for an environment variable.

## Style

Run `gofmt` on edited Go files. Keep comments on the decision a reader cannot see from the next line: why a table exists, why a header is rejected, why a query key is ignored. Match the names already in the package. Leave the filer, virtual-hosted bucket DNS, and unrequested S3 operations unimplemented.
