# LocalS3 API Support

LocalS3 speaks a small subset of the Amazon S3 REST API over path-style
addressing (`http://host:9000/<bucket>/<key>`). Virtual-hosted-style bucket DNS
is not served. All state lives on the local filesystem; there is no database
and no external object store.

## Supported operations

| Operation | Method & path | Document |
|---|---|---|
| `CreateBucket` | `PUT /{bucket}` | [create-bucket.md](create-bucket.md) |
| `PutObject` | `PUT /{bucket}/{key}` | [put-object.md](put-object.md) |
| `CopyObject` | `PUT /{bucket}/{key}` + `x-amz-copy-source` | [copy-object.md](copy-object.md) |
| `GetObject` | `GET /{bucket}/{key}` | [get-object.md](get-object.md) |
| Health check | `GET /_local/healthz` | [health.md](health.md) |

## Routing rules (`internal/s3/server.go`)

1. `GET /_local/healthz` is handled before anything else (it is not a bucket;
   bucket names cannot contain `_`).
2. The path is split into `bucket` and `key` on the first `/`.
3. Empty bucket → `404 NoSuchBucket`.
4. `PUT` with an empty key (`PUT /{bucket}`) → `CreateBucket`.
5. `PUT` with a non-empty key → `PutObject`, or `CopyObject` when the request
   carries an `x-amz-copy-source` header.
6. `GET` with a non-empty key → `GetObject`.
7. Any other method/path → `501 NotImplemented`.

## Common behavior

- **Auth**: AWS Signature Version 4, header or presigned query form, using the
  single configured `ACCESS_KEY`/`SECRET_KEY` and `REGION`. See
  [../architecture.md](../architecture.md#authentication-internal-sigv4).
- **Query parameters**: `x-amz-*` (presign) and `x-id` (SDK operation tag) are
  accepted and ignored; any other subresource query parameter →
  `501 NotImplemented`.
- **Errors**: XML body of the form
  `<?xml version="1.0" encoding="UTF-8"?><Error><Code>…</Code><Message>…</Message><Resource>…</Resource><RequestId>…</RequestId></Error>`
  with the matching HTTP status.
- **Response headers**: every response carries `Server: LocalS3`,
  `x-amz-request-id`, and `x-amz-id-2`.

## Not implemented

Every other S3 operation — including `HeadObject`, `DeleteObject`,
`ListObjects`, `ListBuckets`, `DeleteBucket`, multipart upload, versioning, and
object/bucket ACL and tagging subresources — returns `501 NotImplemented`.
Server-side encryption, Object Lock, append writes, `aws-chunked` bodies,
range reads, and checksums other than MD5/SHA-256 are rejected explicitly
rather than silently ignored.
