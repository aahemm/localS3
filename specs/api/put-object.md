# PutObject

```http
PUT /{bucket}/{key}
```

Stores an object. The bucket must already exist. The operation is all-or-
nothing: the `200` response is sent only after the bytes and the object record
have been renamed into place on the local filesystem.

## Request

- **Body**: the object bytes, read in 1 MiB slices into a scratch file. The
  whole object becomes one blob. Maximum object size is 5 GiB.
- **Key**: must not contain a NUL byte; max length 1024 bytes.

### Stored headers

| Header | Notes |
|---|---|
| `Content-Type` | Defaults to `application/octet-stream`. |
| `Content-Disposition` | Stored verbatim. |
| `Content-Encoding` | Stored verbatim (`aws-chunked` is rejected). |
| `Content-Language` | Stored verbatim. |
| `Cache-Control` | Stored verbatim. |
| `Expires` | Stored verbatim. |
| `x-amz-meta-*` | User metadata; total key+value size ≤ 2048 bytes. |
| `x-amz-tagging` | URL-encoded tags; max 10, key ≤ 128, value ≤ 256. |
| `x-amz-website-redirect-location` | Stored verbatim. |

### Storage class and ACLs

- `x-amz-storage-class`: empty or `STANDARD` only; anything else →
  `400 InvalidStorageClass`.
- `x-amz-acl`: only empty, `private`, or `bucket-owner-full-control`; grant
  headers (`x-amz-grant-*`) and any other canned ACL →
  `400 AccessControlListNotSupported`.

### Integrity headers

- `Content-MD5` and `x-amz-checksum-md5` (base64 MD5) are verified against the
  stored bytes; if both are present they must agree.
- `x-amz-checksum-sha256` (hex or base64 SHA-256) is verified against the
  stored bytes and echoed on success.
- `x-amz-content-sha256` must be `UNSIGNED-PAYLOAD` or the hex SHA-256 of the
  raw body. Header auth must send it; presigned URLs may omit it.
- `x-amz-sdk-checksum-algorithm` may be empty, `SHA256`, or `MD5`, and must be
  consistent with the checksum header sent.
- `x-amz-checksum-type`, if present, must be `FULL_OBJECT`.

### Conditional headers

- `If-Match: "<etag>"` — proceed only if the current object has this ETag.
- `If-None-Match: *` — proceed only if the key does not exist.
- The two cannot be combined. `If-None-Match` accepts only `*`.

Preconditions are checked before bytes are written and re-checked inside the
publication lock, just before the record is renamed into place.

### Other accepted headers

- `x-amz-expected-bucket-owner` — if `OWNER_ID` is configured, must match it.
- `x-amz-request-payer` — if present, must be `requester`.

## Rejected features

| Feature | Result |
|---|---|
| Server-side encryption (`*server-side-encryption*`) | `501 NotImplemented` |
| Object Lock (`x-amz-object-lock-*`) | `501 NotImplemented` |
| Append (`x-amz-write-offset-bytes`) | `501 NotImplemented` |
| `aws-chunked` / `STREAMING-*` payloads | `501 NotImplemented` |
| CRC32/CRC32C/CRC64NVME/SHA1/SHA512/xxhash checksums | `501 NotImplemented` |
| Missing `x-amz-content-sha256` on header auth | `400 InvalidRequest` |
| Any non-`x-amz-*`/`x-id` query subresource | `501 NotImplemented` |

## Success response

`200 OK` with:

- `ETag: "<hex-md5-of-body>"`
- `x-amz-checksum-sha256` and `x-amz-checksum-type: FULL_OBJECT` when a SHA-256
  checksum was supplied or computed
- `Content-Length: 0`

## Errors

| Status | Code | When |
|---|---|---|
| 400 | `BadDigest` | MD5 or SHA-256 of the body does not match. |
| 400 | `IncompleteBody` | Actual bytes differ from `Content-Length`. |
| 400 | `EntityTooLarge` | Body exceeds 5 GiB. |
| 400 | `KeyTooLongError` | Key longer than 1024 bytes. |
| 400 | `InvalidArgument` | Bad key, checksum, precondition, or header value. |
| 400 | `InvalidDigest` | Malformed MD5 digest. |
| 400 | `MetadataTooLarge` | User metadata over 2048 bytes. |
| 400 | `InvalidTag` | Malformed or oversized tagging header. |
| 400 | `InvalidStorageClass` | Storage class other than `STANDARD`. |
| 400 | `AccessControlListNotSupported` | Unsupported ACL. |
| 403 | `AccessDenied` / `SignatureDoesNotMatch` / `InvalidAccessKeyId` / `RequestTimeTooSkewed` | SigV4 failure or owner mismatch. |
| 404 | `NoSuchBucket` | Bucket does not exist. |
| 409 | `ConditionalRequestConflict` | Precondition passed initially but failed at publication. |
| 412 | `PreconditionFailed` | `If-Match`/`If-None-Match` did not hold. |
| 501 | `NotImplemented` | Unsupported feature or subresource. |

## Notes

- An unconditional overwrite is last-committer-wins.
- On any failure before publication, the scratch file is discarded and the
  previous object is left unchanged.
- `?x-id=PutObject` (appended by the AWS SDK) is accepted and ignored.
