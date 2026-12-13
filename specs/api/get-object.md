# GetObject

```http
GET /{bucket}/{key}
```

Reads an object from the local filesystem. The record and the blob are opened
under the bucket's shared lock, so the conditionals are evaluated against the
exact bytes being served.

## Request

- **Body**: none.
- **Key**: must not contain a NUL byte; max length 1024 bytes.

### Response headers

Stored headers are echoed: `Content-Type`, `Content-Disposition`,
`Content-Encoding`, `Content-Language`, `Cache-Control`, `Expires`,
`x-amz-website-redirect-location`, and every `x-amz-meta-*`. Also set:

- `ETag: "<hex-md5-of-body>"`
- `Last-Modified` (the record's update time, in HTTP date format)
- `Content-Length` (the stored size)

### Conditional headers

Evaluated in RFC 7232 order:

- `If-Match` — a single ETag or `*`; must match the current ETag.
- `If-Unmodified-Since` — only when no `If-Match` was sent.
- `If-None-Match` — one ETag or a comma-separated list, or `*`.
- `If-Modified-Since` — only when no `If-None-Match` was sent.

Weak validators (`W/"…"`) are rejected with `400 InvalidArgument`. A failed
`If-Match`/`If-Unmodified-Since` is `412 PreconditionFailed`. A satisfied
`If-None-Match`/`If-Modified-Since` is `304 Not Modified` with `ETag` and
`Last-Modified` and no body.

### Checksum mode

- `x-amz-checksum-mode: ENABLED` echoes a stored SHA-256 as
  `x-amz-checksum-sha256` plus `x-amz-checksum-type: FULL_OBJECT`. Any other
  value is `400 InvalidArgument`.

### Other accepted headers

- `x-amz-expected-bucket-owner` — if `OWNER_ID` is configured, must match it.
- `x-amz-request-payer` — if present, must be `requester`.

## Rejected features

| Feature | Result |
|---|---|
| `Range` reads | `501 NotImplemented` |
| Any non-`x-amz-*`/`x-id` query subresource | `501 NotImplemented` |

## Success response

`200 OK` with the stored bytes and the headers above.

## Errors

| Status | Code | When |
|---|---|---|
| 304 | — | `If-None-Match` / `If-Modified-Since` matched. |
| 400 | `InvalidArgument` | Bad key, conditional header, checksum mode, or payer. |
| 400 | `KeyTooLongError` | Key longer than 1024 bytes. |
| 403 | `AccessDenied` / `SignatureDoesNotMatch` / `InvalidAccessKeyId` / `RequestTimeTooSkewed` | SigV4 failure or owner mismatch. |
| 404 | `NoSuchBucket` | Bucket does not exist. |
| 404 | `NoSuchKey` | Key does not exist. |
| 412 | `PreconditionFailed` | `If-Match` / `If-Unmodified-Since` did not hold. |
| 501 | `NotImplemented` | `Range` or an unsupported subresource. |
