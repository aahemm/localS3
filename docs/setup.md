# Setup

This runs LocalS3, a path-style S3 server whose only storage is the local
filesystem. Buckets, object bytes, and object records all live under one data
directory. There is no database and no external object store.

## Start

From the repository root:

```bash
docker compose up --build
```

Compose publishes one port on the host:

| Host port | Process | What talks to it |
|---|---|---|
| `9000` | LocalS3 | AWS CLI, AWS SDK, and any other S3 client |

`docker compose up --build` rebuilds the LocalS3 image. The image is a
two-stage build: `golang:1.22-bookworm` compiles `./cmd/locals3` with
`CGO_ENABLED=0`, and `debian:bookworm-slim` runs that binary as `locals3`.

Storage lives in the named volume `locals3-data`, mounted at `/data` in the
container. Removing the container keeps the volume; `docker compose down -v`
removes it and with it every bucket and object.

## Services

### LocalS3

The service builds `.` and listens on `:9000`. It sets `DATA_DIR=/data`, which
matches the mounted volume.

## LocalS3 environment

`config.FromEnv` reads these variables. Anything else in the environment is
ignored.

| Variable | Compose value | Default when unset | Required | What it does |
|---|---|---|---|---|
| `LISTEN` | `:9000` | `:9000` | no | Address the HTTP server binds. `:9000` listens on every interface inside the container. Compose maps host `9000` to that port |
| `DATA_DIR` | `/data` | `./data` | no | Root directory for all buckets, blobs, and records. The process creates it and `buckets/` if missing |
| `ACCESS_KEY` | `local` | none | yes | SigV4 access key id. The server accepts this one key. The process exits if this or `SECRET_KEY` is empty |
| `SECRET_KEY` | `localsecret` | none | yes | SigV4 secret for `ACCESS_KEY`. Clients set `AWS_SECRET_ACCESS_KEY` to the same value |
| `REGION` | `us-east-1` | `us-east-1` | no | Only credential scope accepted in the signature. A signature for another region is `403 SignatureDoesNotMatch`. `CreateBucket` also uses this value for `LocationConstraint`: `us-east-1` rejects every constraint, and any other region accepts only a constraint equal to this value |
| `OWNER_ID` | unset | empty | no | When set, `PutObject`, `CopyObject`, and `GetObject` require `x-amz-expected-bucket-owner` to be empty or equal to this string. `CopyObject` also checks `x-amz-source-expected-bucket-owner`. A mismatch is `403 AccessDenied`. When empty, those headers are not checked |

## Values that are not environment variables

These are constants in the binary. Setting them in Compose has no effect.

| Constant | Value | Where it applies |
|---|---|---|
| Maximum object size | 5 GiB (`5368709120` bytes) | `PutObject`. A larger body is `400 EntityTooLarge` |
| Body read buffer | 1 MiB | How many bytes are read from the request body at a time while hashing into the scratch file. The whole object becomes one blob |
| Orphan TTL | 24 hours | The sweeper removes scratch files and unreferenced blobs older than this. The age limit keeps a blob a publish is still naming, and readers that just opened a superseded blob, safe |
| Sweep interval | 1 minute | How often the process removes expired scratch files and unreferenced blobs |
| SigV4 clock skew | 15 minutes | Header auth: `X-Amz-Date` must fall inside this window of the server clock. A presigned `X-Amz-Date` may be at most this far in the future. The URL then stays valid until `X-Amz-Date` plus `X-Amz-Expires`, which is not limited to 15 minutes |
| Presign lifetime cap | 604800 seconds (7 days) | `X-Amz-Expires` must be an integer from 1 through 604800. Missing, zero, or larger is `403 SignatureDoesNotMatch`. A request after that lifetime is `403 RequestTimeTooSkewed` |
| Read header timeout | 10 seconds | `http.Server` limit for reading request headers |
| Shutdown timeout | 10 seconds | Grace period after SIGINT or SIGTERM |

## On-disk layout

```text
<DATA_DIR>/buckets/<bucket>/objects/
  .lock                        bucket marker and flock anchor
  <sha256(key)>.json           the object record
  <sha256(key)>.<rand>.blob    one stored version of the bytes
  .tmp-*                       upload scratch, renamed into place
```

The bucket's `.lock` file is created once and never removed; its presence means
the bucket exists. Keys are hashed to file names, so arbitrary S3 keys map to
flat, safe names. Back up the data directory to back up the server; there is no
other state.

## Check that it is up

```bash
curl -sS http://127.0.0.1:9000/_local/healthz
```

A healthy process answers `200` with body `ok`. That check writes and removes a
probe file in the data directory. A failed write answers `503` with body
`storage`. The path is not a bucket: bucket names cannot contain `_`.

## Call it from a client

The server implements `CreateBucket` (`PUT /bucket`), `PutObject`
(`PUT /bucket/key`), `CopyObject` (`PUT /bucket/key` with `x-amz-copy-source`),
and `GetObject` (`GET /bucket/key`). Clients use path-style addressing.
Checksum calculation stays off unless you send MD5 or SHA256, because CRC32 and
`aws-chunked` bodies are rejected.

AWS CLI, talking to the published port from the host:

```bash
export AWS_ACCESS_KEY_ID=local AWS_SECRET_ACCESS_KEY=localsecret AWS_DEFAULT_REGION=us-east-1
export AWS_REQUEST_CHECKSUM_CALCULATION=when_required
aws configure set default.s3.addressing_style path
aws configure set default.s3.payload_signing_enabled false
aws s3api create-bucket --endpoint-url http://127.0.0.1:9000 --bucket photos
aws s3api put-object --endpoint-url http://127.0.0.1:9000 --bucket photos --key hello.txt --body hello.txt
aws s3api get-object --endpoint-url http://127.0.0.1:9000 --bucket photos --key hello.txt out.txt
```

`REGION=us-east-1` means the create call sends no `LocationConstraint`. For
another region, set `REGION` on LocalS3 and pass
`--create-bucket-configuration LocationConstraint=<that region>` on the CLI,
and point `AWS_DEFAULT_REGION` at the same region. The access key and secret in
the client match `ACCESS_KEY` and `SECRET_KEY`.

The AWS SDK for Go uses the same settings: `UsePathStyle` and request checksums
only when the operation requires them. `internal/s3/e2e_aws_test.go` is the
working example. The SDK adds `?x-id=PutObject`. LocalS3 accepts that query and
ignores it.

An HTTP endpoint makes the Go SDK sign the hex SHA256 of the raw body. An HTTPS
endpoint makes it send `UNSIGNED-PAYLOAD`. Both are accepted. This Compose file
serves plain HTTP.

A presigned URL is a different clock. `X-Amz-Expires` may be up to 604800
seconds (7 days) after `X-Amz-Date`. The 15-minute skew applies to header auth,
and to how far in the future a presigned `X-Amz-Date` may be. The AWS SDK for
Go presigns `PutObject` with `UNSIGNED-PAYLOAD` and does not put
`x-amz-content-sha256` on the URL. LocalS3 accepts that omission.

## Running LocalS3 on the host instead of in Compose

Build and run the binary directly, pointing `DATA_DIR` at a local directory:

```bash
go build -o locals3 ./cmd/locals3
ACCESS_KEY=local SECRET_KEY=localsecret DATA_DIR=./data ./locals3
```

There are no other services to start. The process owns the data directory; run
one instance per data directory.
