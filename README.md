# SoloS3

Path-style S3 server. Object bytes live on SeaweedFS volume servers. Object records live in Postgres. The SeaweedFS filer is not used.

CreateBucket and PutObject are the operations this server implements.

## Architecture

```text
PUT /bucket/key
        │
        ▼
SoloS3
  SigV4, headers, checksums
        │
        ├─ Postgres: the object row (key, size, ETag, metadata, chunk list)
        │
        └─ SeaweedFS master :9333  ──assign file id──▶  volume server :8080
```

A volume server stores needles addressed by a file id such as `3,01637037d6`. It does not know buckets or keys. The master reserves the file id and names the volume server that should receive the bytes. Replication is a property of that assignment (`000`, `001`, …), not a copy loop in SoloS3.

PutObject is all or nothing:

1. The bucket must already exist. Create it with `CreateBucket` (`PUT /bucket`). A missing bucket is `NoSuchBucket`.
2. `If-Match` / `If-None-Match: *` are checked before any byte is written. A failure here is `412 PreconditionFailed`.
3. The body is read in chunks (8 MiB by default, 5 GiB maximum). Each chunk is `POST /dir/assign?collection=<bucket>` and then `PUT` to the volume server. The file id is recorded as pending before the upload.
4. The ETag is the hex MD5 of the whole body. `Content-MD5` and `x-amz-checksum-sha256` are checked against the bytes just stored. A mismatch deletes the new needles and does not change the object row (`400 BadDigest`).
5. One Postgres transaction replaces the object row and its chunk list. The previous file ids are marked garbage in that same transaction. The `200` response, with a quoted ETag, is sent only after that commit.
6. A sweeper claims pending needles older than 24 hours and deletes those volume bytes only after the pending row is gone. A commit that loses that race does not publish the file id. Garbage left by a failed volume delete is removed the same way, and a file id that a chunk still references is kept. A crash cannot publish a partial object, because clients only see a key that has a committed row.

An unconditional overwrite stores new needles, commits the new row, then tombstones the old needles. Two overlapping unconditional puts: the last transaction to commit is the object. A precondition that passes the initial check and fails inside the commit is `409 ConditionalRequestConflict`.

Addressing is path-style: `PUT /photos/hello.txt`. The AWS sample uses `PUT /hello.txt` with `Host: photos.s3.amazonaws.com`. That is the same operation. This server does not serve virtual-hosted bucket DNS.

## What PutObject accepts

Stored and returned on success: body, `Content-Type` (default `application/octet-stream`), `Content-Disposition`, `Content-Encoding`, `Content-Language`, `Cache-Control`, `Expires`, `x-amz-meta-*`, `x-amz-tagging`, `x-amz-website-redirect-location`. Storage class `STANDARD` only. ACLs `private` and `bucket-owner-full-control` are accepted and ignored; any other ACL is `AccessControlListNotSupported`.

Integrity: `Content-MD5`, `x-amz-checksum-md5`, `x-amz-checksum-sha256`, and `x-amz-content-sha256` as either `UNSIGNED-PAYLOAD` or the hex SHA256 of the raw body. Header auth must send `x-amz-content-sha256`. A presigned URL may omit it, which means `UNSIGNED-PAYLOAD`. Signature Version 4 header auth must be within 15 minutes of `X-Amz-Date`. A presigned URL stays valid for `X-Amz-Expires` seconds after `X-Amz-Date`, from 1 second through 7 days (604800).

Refused, so the server does not pretend to honor them: server-side encryption, Object Lock, append (`x-amz-write-offset-bytes`), aws-chunked streaming bodies, checksums other than MD5 and SHA256, and every S3 operation other than CreateBucket, PutObject, and CopyObject.

`CreateBucket` accepts an empty body, or a `CreateBucketConfiguration` whose `LocationConstraint` matches the server region. `us-east-1` is not sent as a constraint. A second create of a bucket you already own is `409 BucketAlreadyOwnedByYou`. A bucket is one SeaweedFS collection. Deleting that collection comes with DeleteBucket, which is not implemented yet.

`CopyObject` is `PUT /destination` with `x-amz-copy-source: /bucket/key`. The bytes are read from the source needles and written to new needles, so the two keys do not share a file id. `x-amz-metadata-directive` and `x-amz-tagging-directive` default to `COPY`: content type, the other stored headers, user metadata, the website redirect, and tags come from the source, and the same headers on the request are ignored. `REPLACE` stores the request headers instead. A copy onto the same key requires `x-amz-metadata-directive: REPLACE`. `x-amz-copy-source-if-match`, `x-amz-copy-source-if-none-match`, `x-amz-copy-source-if-modified-since`, and `x-amz-copy-source-if-unmodified-since` apply to the source object. The success body is `CopyObjectResult`.

## Run

```bash
docker compose up --build
```

The volume server must advertise an address SoloS3 can reach. In Compose that is `-ip=volume`. Set `WEED_USE_PUBLIC_URL=true` when the master’s `publicUrl` is the reachable one instead.

Create a bucket and put an object with the AWS CLI. Checksum calculation and payload signing have to be turned off because aws-chunked and CRC32 are not implemented:

```bash
export AWS_ACCESS_KEY_ID=solo AWS_SECRET_ACCESS_KEY=soloseekret AWS_DEFAULT_REGION=us-east-1
export AWS_REQUEST_CHECKSUM_CALCULATION=when_required
aws configure set default.s3.addressing_style path
aws configure set default.s3.payload_signing_enabled false
aws s3api create-bucket --endpoint-url http://127.0.0.1:9000 --bucket photos
aws s3api put-object --endpoint-url http://127.0.0.1:9000 --bucket photos --key hello.txt --body hello.txt
```

`GET /_solo/healthz` checks Postgres and the master. Bucket names cannot contain `_`, so this path is not a bucket.

`internal/s3/e2e_aws_test.go` runs the same two calls through the AWS SDK for Go: path-style addressing, and request checksums only when the operation requires them. The SDK appends `?x-id=PutObject`. That parameter is ignored.

## Configuration

Every SoloS3 variable, Compose service, and SeaweedFS flag is explained in [docs/setup.md](docs/setup.md).
