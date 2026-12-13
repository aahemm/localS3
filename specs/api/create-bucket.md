# CreateBucket

```http
PUT /{bucket}
```

Creates a bucket. A bucket is one directory under `<DATA_DIR>/buckets/`; its
`.lock` marker file is created once with `O_EXCL`, so exactly one concurrent
create wins.

## Request

- **Body**: empty, or a `CreateBucketConfiguration` XML document:

  ```xml
  <CreateBucketConfiguration xmlns="http://s3.amazonaws.com/doc/2006-03-01/">
    <LocationConstraint>eu-west-1</LocationConstraint>
  </CreateBucketConfiguration>
  ```

  The body is limited to 1 MiB. If `x-amz-content-sha256` declares a hex
  SHA-256 (not `UNSIGNED-PAYLOAD`/`STREAMING-*`), it must match the body.

## Validation

- **Bucket name** must match `^[a-z0-9][a-z0-9.\-]{1,61}[a-z0-9]$`, must not
  contain `..`, and must not be an IP address literal.
- **LocationConstraint**: with `REGION=us-east-1` no constraint is allowed;
  otherwise the constraint must equal `REGION`.
- **Grant headers** (`x-amz-grant-*`) are rejected.
- **Object Lock** (`x-amz-bucket-object-lock-enabled: true`) → `501`.
- **Canned ACL**: only empty, `private`, or `bucket-owner-full-control`.
- **Object ownership**: only empty or `BucketOwnerEnforced`.
- **Subresource query parameters** → `501 NotImplemented`.

## Success response

`200 OK` with:

- `Location: /{bucket}`
- `Content-Length: 0`

## Errors

| Status | Code | When |
|---|---|---|
| 400 | `InvalidBucketName` | Name fails the bucket-name rules. |
| 400 | `InvalidLocationConstraint` | Constraint is not allowed for the region. |
| 400 | `MalformedXML` | Body is not valid `CreateBucketConfiguration`. |
| 400 | `InvalidArgument` | Unsupported grant header / ACL / object ownership, or `x-amz-content-sha256` malformed. |
| 400 | `XAmzContentSHA256Mismatch` | Declared SHA-256 does not match the body. |
| 403 | `AccessDenied` / `SignatureDoesNotMatch` / `InvalidAccessKeyId` / `RequestTimeTooSkewed` | SigV4 failure. |
| 409 | `BucketAlreadyOwnedByYou` | Bucket already exists. |
| 501 | `NotImplemented` | Object Lock requested, or a subresource query is present. |

## Notes

- Deleting a bucket (and its directory) is **not** implemented.
- Re-creating an existing bucket is always `409 BucketAlreadyOwnedByYou`; there
  is no cross-account distinction.
