# CopyObject

```http
PUT /{bucket}/{key}
x-amz-copy-source: /{source-bucket}/{source-key}
```

CopyObject is the same `PUT` route as PutObject; the presence of
`x-amz-copy-source` selects it. The source blob is read from the local
filesystem and written to a **new** blob, so the source and destination never
share a file.

## Request

- **`x-amz-copy-source`** (required): `/bucket/key`, optionally URL-escaped.
  A `?versionId=` query is rejected (`501`, versioning not implemented).
- **Body**: must be empty (at most 1 MiB is read and discarded). If
  `x-amz-content-sha256` / `Content-MD5` / `x-amz-checksum-md5` are present,
  they are validated against this body, but the stored bytes come from the
  source.

### Directives

| Header | Values | Effect |
|---|---|---|
| `x-amz-metadata-directive` | `COPY` (default), `REPLACE` | `COPY` takes Content-Type, other stored headers, user metadata, and website redirect from the source; `REPLACE` stores the request headers. |
| `x-amz-tagging-directive` | `COPY` (default), `REPLACE` | `COPY` takes tags from the source; `REPLACE` stores `x-amz-tagging`. |

Copying an object onto its own key requires `x-amz-metadata-directive:
REPLACE`; otherwise it is `400 InvalidRequest`.

### Source preconditions

Evaluated against the source object before copying:

- `x-amz-copy-source-if-match`
- `x-amz-copy-source-if-none-match` (a single ETag or `*`)
- `x-amz-copy-source-if-modified-since`
- `x-amz-copy-source-if-unmodified-since`

`if-match` and `if-none-match` cannot be combined. A failed source
precondition is `412 PreconditionFailed`.

### Destination preconditions and other headers

- `If-Match` / `If-None-Match: *` apply to the destination key (same rules as
  PutObject).
- `x-amz-storage-class`, `x-amz-acl`, `x-amz-tagging`, `x-amz-meta-*`,
  `x-amz-website-redirect-location`, `x-amz-expected-bucket-owner`,
  `x-amz-source-expected-bucket-owner`, and `x-amz-request-payer` are validated
  the same way as in PutObject.
- `x-amz-checksum-algorithm: SHA256` computes and returns a full-object
  SHA-256; `x-amz-checksum-sha256` supplies one explicitly. Other algorithms →
  `400 InvalidRequest`.

## Success response

`200 OK` with `Content-Type: application/xml` and a `CopyObjectResult` body:

```xml
<?xml version="1.0" encoding="UTF-8"?>
<CopyObjectResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/">
  <LastModified>2026-12-10T00:00:00.000Z</LastModified>
  <ETag>"&lt;hex-md5&gt;"</ETag>
  <ChecksumSHA256>…</ChecksumSHA256>
</CopyObjectResult>
```

- `ETag` header mirrors the result ETag.
- `x-amz-checksum-sha256` / `x-amz-checksum-type: FULL_OBJECT` are set when a
  SHA-256 checksum was produced.

## Errors

CopyObject reuses PutObject's error mapping, plus:

| Status | Code | When |
|---|---|---|
| 400 | `InvalidRequest` | Copy onto itself without `REPLACE`, or unsupported checksum algorithm. |
| 404 | `NoSuchKey` | Source object does not exist. |
| 404 | `NoSuchBucket` | Source or destination bucket does not exist. |
| 412 | `PreconditionFailed` | Source or destination precondition failed. |

All other errors (`BadDigest`, `EntityTooLarge`, `NotImplemented`,
`AccessDenied`, `SignatureDoesNotMatch`, …) behave as in
[put-object.md](put-object.md).
