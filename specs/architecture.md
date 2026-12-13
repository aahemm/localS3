# LocalS3 Architecture

LocalS3 is a small, path-style S3 server written in Go (module
`github.com/aahemm/localS3`, Go 1.22). It is deliberately narrow: every
bucket, every object's bytes, and every object's metadata live on the local
filesystem under one data directory. There is no database and no object
server; the process owns its storage.

Four S3 operations are implemented: `CreateBucket`, `PutObject`,
`CopyObject`, and `GetObject`. Every other S3 operation returns
`NotImplemented`.

## High-level shape

```text
client (AWS CLI / SDK, path-style)
        │  PUT /bucket  |  PUT /bucket/key  |  GET /bucket/key
        │  PUT /bucket/key + x-amz-copy-source
        ▼
internal/s3        HTTP layer: routing, SigV4 auth, header validation, XML errors
        │
        ▼
internal/objects   business logic: streaming writes, checksums, copy, conditionals
        │
        ▼
internal/store     local filesystem: buckets, blobs, JSON records, locks, sweep
```

Supporting packages:

- `internal/config` reads process configuration from the environment.
- `internal/sigv4` verifies and produces AWS Signature Version 4 (header and
  presigned query forms).
- `cmd/locals3/main.go` wires everything together and runs the HTTP server plus
  the background sweeper.
- The `_test.go` files are test support only.

## Process startup (`cmd/locals3/main.go`)

1. `config.FromEnv()` loads configuration and fails fast on missing required
   values.
2. `store.Open()` resolves `DATA_DIR`, creates it, and ensures `buckets/`
   exists.
3. An `objects.Service` is created with the store.
4. A background goroutine (`sweep`) runs every minute, calling
   `Service.Sweep` to remove abandoned scratch files and unreferenced blobs.
5. An `http.Server` serves `s3.Handler` on `LISTEN` (default `:9000`) with a
   10-second read-header timeout. `SIGINT`/`SIGTERM` trigger a graceful
   10-second shutdown.

## Storage model

One directory per bucket, one JSON record and one blob per object version:

```text
<DATA_DIR>/buckets/<bucket>/objects/
  .lock                        bucket marker and flock anchor
  <sha256(key)>.json           the object record; one per key
  <sha256(key)>.<rand>.blob    one stored version of the bytes
  .tmp-*                       upload scratch, renamed into place
```

- The bucket's `.lock` file is the marker: created once with `O_EXCL`, never
  renamed or deleted. Its presence means the bucket exists.
- The record holds the key, size, ETag, stored headers, user metadata, tags,
  checksum, timestamps, and the name of the blob it currently names.
- File names are the SHA-256 of the key, so arbitrary S3 keys (slashes, dot
  segments, non-UTF-8 bytes) map to flat, safe names.

### Publication

An upload streams into a `.tmp-*` scratch file in the bucket's object
directory, hashing as it goes. `Store.Publish` then takes the bucket's
exclusive `flock`, re-checks the precondition, renames the scratch file to a
version-unique `.blob` name, fsyncs it, and finally renames the new record
over the key's record. The record rename is the publication point.

A reader takes the bucket's shared `flock` while it reads the record and opens
the blob, so it can never pair a record with bytes it does not name. Blobs are
never deleted while referenced, so an open handle stays valid after the lock
is released.

### Crash safety and the sweeper

The sweeper runs every minute and, under each bucket's exclusive lock, removes:

- `.tmp-*` scratch files older than the TTL (24 h), and
- `.blob` files older than the TTL that no record names (a blob orphaned by a
  crash between its rename and the record rename, or the previous version of a
  key that has since been overwritten).

The age limit keeps a blob a publish is still naming into a record, and keeps
readers that opened a superseded blob moments ago safe. A crash can never
expose a partial object: clients only see a key whose record has been renamed
into place.

## Write path (`PutObject`)

`objects.Service.Put` is the core algorithm:

1. **Bucket check** — the bucket's `.lock` must exist (`NoSuchBucket`).
2. **Size check** — a declared `Content-Length` over 5 GiB is `EntityTooLarge`.
3. **Precheck** — `If-Match` / `If-None-Match: *` are checked before any bytes
   are written (fast failure, `412 PreconditionFailed`).
4. **Streaming write** — the body is read in 1 MiB slices into the scratch
   file, accumulating MD5 and (when requested) SHA-256 over the whole body.
5. **Integrity** — the ETag is the hex MD5 of the whole body. `Content-MD5`,
   `x-amz-checksum-md5`, and `x-amz-checksum-sha256` are compared against the
   bytes just written. A mismatch discards the scratch file and leaves the
   previous object unchanged (`BadDigest`).
6. **Publish** — `Store.Publish` renames bytes and record (see above). The
   `200` response is sent only after the record rename and fsync succeed.

A precondition that passes the initial check and fails inside `Publish` is
`409 ConditionalRequestConflict`. An unconditional overwrite is
last-committer-wins.

## Read path (`GetObject`)

`objects.Service.Get` opens the record and the blob under the bucket's shared
lock, then evaluates RFC 7232 conditionals in order (`If-Match`, then
`If-Unmodified-Since` when no `If-Match`, then `If-None-Match`, then
`If-Modified-Since` when no `If-None-Match`). A failed precondition is
`412 PreconditionFailed`; a satisfied `If-None-Match`/`If-Modified-Since` is
`304 Not Modified`. The HTTP layer streams the blob with the stored headers.

`Range` reads are not implemented and are rejected with `501`. With
`x-amz-checksum-mode: ENABLED`, a stored SHA-256 is echoed as
`x-amz-checksum-sha256`.

## Copy path (`CopyObject`)

`objects.Service.Copy` opens the source record and blob, evaluates the source
preconditions (`x-amz-copy-source-if-*`), and feeds the source stream through
the normal `Put` path for the destination. The destination gets its own blob,
so the two keys never share a file; overwriting one cannot change what a
reader of the other sees. Metadata and tags follow
`x-amz-metadata-directive` / `x-amz-tagging-directive` (`COPY` by default,
`REPLACE` to store request headers). Copying onto the same key requires
`REPLACE`.

## Authentication (`internal/sigv4`)

- One access key/secret pair (`ACCESS_KEY`/`SECRET_KEY`) is accepted.
- Signature Version 4 is verified for both `Authorization` header auth and
  presigned query URLs (`X-Amz-Algorithm`, `X-Amz-Credential`, …).
- The credential scope must be `s3` in the configured `REGION` with terminator
  `aws4_request`.
- Header auth must be within 15 minutes of `X-Amz-Date`. A presigned URL is
  valid from `X-Amz-Date` for `X-Amz-Expires` seconds (1 s – 7 days).
- Every signed `x-amz-*` header must be listed in `SignedHeaders`.
- `x-amz-content-sha256` may be `UNSIGNED-PAYLOAD` or the hex SHA-256 of the
  body; header auth must send it, presigned URLs may omit it.

## HTTP layer (`internal/s3`)

- `Handler.ServeHTTP` sets `Server`, `x-amz-request-id`, and `x-amz-id-2`
  headers, special-cases `GET /_local/healthz`, then splits the path into
  `bucket`/`key`.
- Empty bucket → `404 NoSuchBucket`.
- `PUT` with empty key → `CreateBucket`; `PUT` with a key → `PutObject`, or
  `CopyObject` when `x-amz-copy-source` is present.
- `GET` with a key → `GetObject`.
- Every other method/path → `501 NotImplemented`.
- Errors are rendered as S3-style XML (`<Error><Code>…`) via `writeError`.
- Addressing is path-style only; virtual-hosted bucket DNS is not served.

## Configuration (`internal/config`)

Read from the environment; unknown variables are ignored.

| Variable | Default | Required | Meaning |
|---|---|---|---|
| `LISTEN` | `:9000` | no | HTTP bind address. |
| `DATA_DIR` | `./data` | no | Root directory holding all buckets, blobs, and records. |
| `ACCESS_KEY` / `SECRET_KEY` | — | yes | The single SigV4 credential pair. |
| `REGION` | `us-east-1` | no | Accepted credential region and bucket location constraint. |
| `OWNER_ID` | empty | no | If set, enforces `x-amz-expected-bucket-owner` (and source owner on copy). |

Compiled-in constants: max object size 5 GiB, orphan TTL 24 h, sweep interval
1 minute, body read buffer 1 MiB, SigV4 header skew 15 minutes, presign cap
7 days, read-header timeout 10 s, shutdown timeout 10 s.

## Deployment

- `docker-compose.yml` runs one LocalS3 container with a named volume mounted
  at `/data` and published on host port `9000`.
- `Dockerfile` is a two-stage build: `golang:1.22-bookworm` compiles
  `./cmd/locals3` with `CGO_ENABLED=0`; `debian:bookworm-slim` runs the binary.
- `docs/setup.md` documents every variable and the Compose service.

## Deliberate limitations

- Only `CreateBucket`, `PutObject`, `CopyObject`, and `GetObject`; no delete,
  list, or multipart.
- Single-process storage: the `flock`-based locking assumes one host and a
  filesystem with working advisory locks. There is no replication.
- Only `STANDARD` storage class; ACLs `private` and
  `bucket-owner-full-control` are accepted and ignored.
- No server-side encryption, Object Lock, append writes, `aws-chunked`
  streaming bodies, versioning, range reads, or checksums other than
  MD5/SHA-256.
- No virtual-hosted-style addressing.
