# LocalS3

Path-style S3 server backed entirely by the local filesystem. Buckets, object
bytes, and object metadata all live under one data directory. There is no
database and no external object store.

`CreateBucket`, `PutObject`, `CopyObject`, and `GetObject` are the operations
this server implements.

## Architecture

```text
PUT /bucket/key   GET /bucket/key
        │
        ▼
LocalS3
  SigV4, headers, checksums, conditionals
        │
        ▼
<DATA_DIR>/buckets/<bucket>/objects/
  .lock                        bucket marker and flock anchor
  <sha256(key)>.json           the object record
  <sha256(key)>.<rand>.blob    one stored version of the bytes
  .tmp-*                       upload scratch, renamed into place
```

An object is one blob plus one JSON record. A bucket is a directory whose
`.lock` file is its existence marker. Keys are hashed to flat, safe file names,
so any S3 key can be stored.

PutObject is all or nothing:

1. The bucket must already exist. Create it with `CreateBucket` (`PUT /bucket`).
   A missing bucket is `NoSuchBucket`.
2. `If-Match` / `If-None-Match: *` are checked before any byte is written. A
   failure here is `412 PreconditionFailed`.
3. The body streams into a scratch file (1 MiB read slices, 5 GiB maximum),
   hashing MD5 and, when requested, SHA-256 as it goes.
4. The ETag is the hex MD5 of the whole body. `Content-MD5` and
   `x-amz-checksum-sha256` are checked against the bytes just written. A
   mismatch discards the scratch file and leaves the previous object unchanged
   (`400 BadDigest`).
5. Publication is two renames under the bucket's exclusive `flock`: the scratch
   file becomes a version-unique `.blob`, then the new record replaces the
   key's record. The record rename is the publication point; the `200` with a
   quoted ETag is sent only after it and its fsync succeed.
6. A sweeper runs every minute and removes scratch files and unreferenced blobs
   older than 24 hours. A crash cannot publish a partial object, because
   clients only see a key whose record has been renamed into place.

Readers take the bucket's shared `flock` while opening the record and the
blob, so a concurrent publish cannot pair a record with bytes it does not
name. An unconditional overwrite is last-committer-wins; a precondition that
passes the initial check and fails inside publication is
`409 ConditionalRequestConflict`.

Addressing is path-style: `PUT /photos/hello.txt`. This server does not serve
virtual-hosted bucket DNS.

## What PutObject accepts

Stored and returned on success: body, `Content-Type` (default
`application/octet-stream`), `Content-Disposition`, `Content-Encoding`,
`Content-Language`, `Cache-Control`, `Expires`, `x-amz-meta-*`,
`x-amz-tagging`, `x-amz-website-redirect-location`. Storage class `STANDARD`
only. ACLs `private` and `bucket-owner-full-control` are accepted and ignored;
any other ACL is `AccessControlListNotSupported`.

Integrity: `Content-MD5`, `x-amz-checksum-md5`, `x-amz-checksum-sha256`, and
`x-amz-content-sha256` as either `UNSIGNED-PAYLOAD` or the hex SHA256 of the
raw body. Header auth must send `x-amz-content-sha256`. A presigned URL may
omit it, which means `UNSIGNED-PAYLOAD`. Signature Version 4 header auth must
be within 15 minutes of `X-Amz-Date`. A presigned URL stays valid for
`X-Amz-Expires` seconds after `X-Amz-Date`, from 1 second through 7 days
(604800).

Refused, so the server does not pretend to honor them: server-side encryption,
Object Lock, append (`x-amz-write-offset-bytes`), aws-chunked streaming bodies,
range reads, checksums other than MD5 and SHA256, and every S3 operation other
than CreateBucket, PutObject, CopyObject, and GetObject.

`CreateBucket` accepts an empty body, or a `CreateBucketConfiguration` whose
`LocationConstraint` matches the server region. `us-east-1` is not sent as a
constraint. A second create of a bucket you already own is
`409 BucketAlreadyOwnedByYou`. Deleting a bucket is not implemented yet.

`CopyObject` is `PUT /destination` with `x-amz-copy-source: /bucket/key`. The
source blob is read and written to a new blob, so the two keys do not share a
file. `x-amz-metadata-directive` and `x-amz-tagging-directive` default to
`COPY`: content type, the other stored headers, user metadata, the website
redirect, and tags come from the source, and the same headers on the request
are ignored. `REPLACE` stores the request headers instead. A copy onto the
same key requires `x-amz-metadata-directive: REPLACE`.
`x-amz-copy-source-if-*` headers apply to the source object. The success body
is `CopyObjectResult`.

`GetObject` streams the stored blob with its stored headers and
`ETag`/`Last-Modified`. `If-Match`, `If-None-Match`, `If-Modified-Since`, and
`If-Unmodified-Since` are evaluated in RFC 7232 order; a satisfied
`If-None-Match`/`If-Modified-Since` is `304 Not Modified`.
`x-amz-checksum-mode: ENABLED` echoes a stored SHA-256. `Range` reads are not
implemented.

## Run

```bash
docker compose up --build
```

The container stores everything in a named volume mounted at `/data`.

Create a bucket, put an object, and read it back with the AWS CLI. Checksum
calculation and payload signing have to be turned off because aws-chunked and
CRC32 are not implemented:

```bash
export AWS_ACCESS_KEY_ID=local AWS_SECRET_ACCESS_KEY=localsecret AWS_DEFAULT_REGION=us-east-1
export AWS_REQUEST_CHECKSUM_CALCULATION=when_required
aws configure set default.s3.addressing_style path
aws configure set default.s3.payload_signing_enabled false
aws s3api create-bucket --endpoint-url http://127.0.0.1:9000 --bucket photos
aws s3api put-object --endpoint-url http://127.0.0.1:9000 --bucket photos --key hello.txt --body hello.txt
aws s3api get-object --endpoint-url http://127.0.0.1:9000 --bucket photos --key hello.txt out.txt
```

`GET /_local/healthz` checks that the data directory is present and writable.
Bucket names cannot contain `_`, so this path is not a bucket.

`internal/s3/e2e_aws_test.go` exercises the same calls through the AWS SDK for
Go: path-style addressing, and request checksums only when the operation
requires them. The SDK appends `?x-id=PutObject`. That parameter is ignored.

## Configuration

Every LocalS3 variable and the Compose service are explained in
[docs/setup.md](docs/setup.md).
