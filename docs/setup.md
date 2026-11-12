# Setup

This runs SoloS3, Postgres, a SeaweedFS master, and one SeaweedFS volume server. Object bytes go to the volume server. Object records go to Postgres. The SeaweedFS filer is not started, and SoloS3 does not call it.

## Start

From the repository root:

```bash
docker compose up --build
```

Compose publishes three ports on the host:

| Host port | Process | What talks to it |
|---|---|---|
| `9000` | SoloS3 | AWS CLI, AWS SDK, and any other S3 client |
| `5432` | Postgres | SoloS3 inside the network. The host mapping is there so you can inspect `solo` |
| `9333` | SeaweedFS master | SoloS3 inside the network. The host mapping is there so you can open the master UI |

The volume server listens on port `8080` inside the Compose network only. Its port is not published. SoloS3 is the client that uploads needles.

`docker compose up --build` rebuilds the SoloS3 image. The image is a two-stage build: `golang:1.22-bookworm` compiles `./cmd/solos3` with `CGO_ENABLED=0`, and `debian:bookworm-slim` runs that binary as `solos3`.

Postgres data and the volume directory `/data` live in the container writable layer. Removing the container removes the buckets, the object rows, and the needles.

## Services

### Postgres

Image `postgres:16`.

| Compose setting | Value | Meaning |
|---|---|---|
| `POSTGRES_USER` | `solo` | Role SoloS3 logs in as |
| `POSTGRES_PASSWORD` | `solo` | Password for that role |
| `POSTGRES_DB` | `solo` | Database created at first start |

`DATABASE_URL` on the SoloS3 service must use the same user, password, and database. The host in that URL is the Compose service name `postgres`, not `localhost`.

### SeaweedFS master

Image `chrislusf/seaweedfs:latest`. The image entrypoint recognizes `master` and adds its own flags, then runs `weed`. The process that actually starts is:

```text
weed -logtostderr=true master -mdir=/data -volumeSizeLimitMB=1024 -ip=master -port=9333
```

| Flag | Value | Where it is set | Meaning |
|---|---|---|---|
| `-mdir` | `/data` | image entrypoint | Directory for master metadata. It is this container's own `/data`, not the volume server's disk |
| `-volumeSizeLimitMB` | `1024` | image entrypoint | Maximum size of one SeaweedFS volume, in megabytes. A needle larger than this cannot be placed |
| `-ip` | `master` | Compose | Hostname the master advertises for itself. Other containers resolve `master` through Compose DNS |
| `-port` | `9333` | Compose | Master HTTP port. SoloS3 calls `http://master:9333` |

SoloS3 uses two master routes: `POST /dir/assign` to reserve a file id, and `GET /dir/lookup` to find a needle again when deleting it. `GET /healthz` is the master half of SoloS3's health check.

### SeaweedFS volume

The image entrypoint recognizes `volume` and adds its own flags. The process that actually starts is:

```text
weed -logtostderr=true volume -dir=/data -max=0 -mserver=master:9333 -ip=volume -port=8080 -dir=/data
```

| Flag | Value | Where it is set | Meaning |
|---|---|---|---|
| `-dir` | `/data` | entrypoint, repeated by Compose | Directory for volume files. Compose repeats the same path. It is not a named volume, and it is not the master's disk |
| `-max` | `0` | image entrypoint | Maximum number of volumes on this server. `0` means no limit |
| `-mserver` | `master:9333` | Compose | Master this volume registers with |
| `-ip` | `volume` | Compose | Hostname written into the master as the volume address. SoloS3 must be able to resolve and reach this name |
| `-port` | `8080` | Compose | Port appended to that hostname. Assign and lookup return `volume:8080` |

`-ip=volume` is the important line. The master returns that address to SoloS3, and SoloS3 then `PUT`s the object bytes to `http://volume:8080/<file id>`. A value of `localhost` would point at SoloS3's own container, and the upload would fail.

This file does not set `-publicUrl`. With the default, `url` and `publicUrl` in the master JSON are the same host. Leave `WEED_USE_PUBLIC_URL` unset. Set it to `true` only after you set `-publicUrl` to an address SoloS3 can route to. Assign and lookup then return that address as `publicUrl`.

Replication is not a volume flag here. SoloS3 sends it on each assign. See `REPLICATION` below.

Volume JWT security is off in this file. When you turn it on in SeaweedFS, the master returns a write token from `/dir/assign` and a token from `/dir/lookup`. SoloS3 sends that token as `Authorization: Bearer` on the volume request. The default write token lives for about 10 seconds, so one chunk must finish uploading inside that window.

### SoloS3

The service builds `.` and listens on `:9000`. It waits for Postgres and the volume container to have started. `depends_on` does not wait for Postgres to accept connections or for the volume to finish registering with the master. If the first request fails during startup, retry it.

## SoloS3 environment

`config.FromEnv` reads these variables. Anything else in the environment is ignored.

| Variable | Compose value | Default when unset | Required | What it does |
|---|---|---|---|---|
| `LISTEN` | `:9000` | `:9000` | no | Address the HTTP server binds. `:9000` listens on every interface inside the container. Compose maps host `9000` to that port |
| `DATABASE_URL` | `postgres://solo:solo@postgres:5432/solo?sslmode=disable` | none | yes | Postgres URL. `sslmode=disable` matches the Compose Postgres image, which speaks plain TCP. The process exits if this is empty |
| `WEED_MASTER` | `http://master:9333` | none | yes | Master base URL, with the scheme. Assign, lookup, and the master health check are joined onto this URL. The process exits if this is empty |
| `ACCESS_KEY` | `solo` | none | yes | SigV4 access key id. The server accepts this one key. The process exits if this or `SECRET_KEY` is empty |
| `SECRET_KEY` | `soloseekret` | none | yes | SigV4 secret for `ACCESS_KEY`. Clients set `AWS_SECRET_ACCESS_KEY` to the same value |
| `REGION` | `us-east-1` | `us-east-1` | no | Only credential scope accepted in the signature. A signature for another region is `403 SignatureDoesNotMatch`. `CreateBucket` also uses this value for `LocationConstraint`: `us-east-1` rejects every constraint, and any other region accepts only a constraint equal to this value |
| `CHUNK_BYTES` | unset, so the default applies | `8388608` (8 MiB) | no | Maximum bytes of one object stored in one SeaweedFS needle. A larger object is split into consecutive needles. Must be a positive integer; any other value stops the process |
| `REPLICATION` | `000` | `000` | no | Passed through on `POST /dir/assign?replication=`. SoloS3 does not copy the bytes. `000` asks the master for a placement with no extra replica. The code is three digits: copies in other data centers, copies on other racks in the same data center, copies on other servers in the same rack. Example: `001` is one extra copy on the same rack. The volume servers in the cluster have to be able to satisfy the placement |
| `WEED_USE_PUBLIC_URL` | unset, so off | off | no | When the value is exactly `true`, assign and lookup use the master's `publicUrl` instead of `url`. Any other value, including `1` or `TRUE`, leaves the default `url` in use |
| `OWNER_ID` | unset | empty | no | When set, `PutObject` and `CopyObject` require `x-amz-expected-bucket-owner` to be empty or equal to this string. `CopyObject` also checks `x-amz-source-expected-bucket-owner`. A mismatch is `403 AccessDenied`. When empty, those headers are not checked |

Changing `POSTGRES_USER`, `POSTGRES_PASSWORD`, or `POSTGRES_DB` means changing `DATABASE_URL` to the same values. Changing the master hostname or port means changing both the master `-ip` / `-port` and `WEED_MASTER`.

One chunk is one needle. The default chunk is 8 MiB, and the image entrypoint caps each SeaweedFS volume at 1024 MB. A `CHUNK_BYTES` larger than that volume limit cannot be assigned.

## Values that are not environment variables

These are constants in the binary. Setting them in Compose has no effect.

| Constant | Value | Where it applies |
|---|---|---|
| Maximum object size | 5 GiB (`5368709120` bytes) | `PutObject`. A larger body is `400 EntityTooLarge` |
| Pending needle TTL | 24 hours | The sweeper claims `pending_blobs` rows older than this, then deletes those volume bytes. A commit publishes a file id only while its pending row is still present. A file id that `chunks` still references is kept |
| Sweep interval | 1 minute | How often the process claims expired pending needles and deletes garbage needles that no chunk still references |
| SigV4 clock skew | 15 minutes | Header auth: `X-Amz-Date` must fall inside this window of the server clock. A presigned `X-Amz-Date` may be at most this far in the future. The URL then stays valid until `X-Amz-Date` plus `X-Amz-Expires`, which is not limited to 15 minutes |
| Presign lifetime cap | 604800 seconds (7 days) | `X-Amz-Expires` must be an integer from 1 through 604800. Missing, zero, or larger is `403 SignatureDoesNotMatch`. A request after that lifetime is `403 RequestTimeTooSkewed` |
| Read header timeout | 10 seconds | `http.Server` limit for reading request headers |
| Shutdown timeout | 10 seconds | Grace period after SIGINT or SIGTERM |
| Volume delete timeout | 30 seconds | Best-effort needle delete after the object row is already committed |

## Check that it is up

```bash
curl -sS http://127.0.0.1:9000/_solo/healthz
```

A healthy process answers `200` with body `ok`. That check pings Postgres and `GET`s the master's `/healthz`. Postgres down answers `503` with body `database`. The master down answers `503` with body `weed`. The path is not a bucket: bucket names cannot contain `_`.

## Call it from a client

The server implements `CreateBucket` (`PUT /bucket`), `PutObject` (`PUT /bucket/key`), and `CopyObject` (`PUT /bucket/key` with `x-amz-copy-source`). Clients use path-style addressing. Checksum calculation stays off unless you send MD5 or SHA256, because CRC32 and `aws-chunked` bodies are rejected.

AWS CLI, talking to the published port from the host:

```bash
export AWS_ACCESS_KEY_ID=solo AWS_SECRET_ACCESS_KEY=soloseekret AWS_DEFAULT_REGION=us-east-1
export AWS_REQUEST_CHECKSUM_CALCULATION=when_required
aws configure set default.s3.addressing_style path
aws configure set default.s3.payload_signing_enabled false
aws s3api create-bucket --endpoint-url http://127.0.0.1:9000 --bucket photos
aws s3api put-object --endpoint-url http://127.0.0.1:9000 --bucket photos --key hello.txt --body hello.txt
```

`REGION=us-east-1` means the create call sends no `LocationConstraint`. For another region, set `REGION` on SoloS3 and pass `--create-bucket-configuration LocationConstraint=<that region>` on the CLI, and point `AWS_DEFAULT_REGION` at the same region. The access key and secret in the client match `ACCESS_KEY` and `SECRET_KEY`.

The AWS SDK for Go uses the same two settings: `UsePathStyle` and request checksums only when the operation requires them. `internal/s3/e2e_aws_test.go` is the working example. The SDK adds `?x-id=PutObject`. SoloS3 accepts that query and ignores it.

An HTTP endpoint makes the Go SDK sign the hex SHA256 of the raw body. An HTTPS endpoint makes it send `UNSIGNED-PAYLOAD`. Both are accepted. This Compose file serves plain HTTP.

A presigned URL is a different clock. `X-Amz-Expires` may be up to 604800 seconds (7 days) after `X-Amz-Date`. The 15-minute skew applies to header auth, and to how far in the future a presigned `X-Amz-Date` may be. The AWS SDK for Go presigns `PutObject` with `UNSIGNED-PAYLOAD` and does not put `x-amz-content-sha256` on the URL. SoloS3 accepts that omission.

## Running SoloS3 on the host instead of in Compose

Point `DATABASE_URL` at `127.0.0.1:5432` and `WEED_MASTER` at `http://127.0.0.1:9333`. The volume's `-ip` must be an address the host process can dial. `volume` is a Compose DNS name and does not resolve on the host. Publish the volume port and set `-ip` to a host-reachable address, or run SoloS3 in the Compose network as the file already does.
