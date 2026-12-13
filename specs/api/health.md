# Health check

```http
GET /_local/healthz
```

An unauthenticated liveness check handled before S3 routing. It is not a
bucket path: bucket names cannot contain `_`, so `/_local/healthz` can never
collide with a real bucket.

## Behavior

`Store.Ping` writes an empty `.healthz` probe file in the data directory and
removes it. That proves the data directory is present and writable.

## Responses

| Status | Body | Meaning |
|---|---|---|
| `200 OK` | `ok` | The data directory is present and writable. |
| `503 Service Unavailable` | `storage` | The probe write failed. |

## Notes

- It requires no SigV4 signature.
- It is the only non-`GET`-object request the server answers with success; all
  other methods/paths return `501 NotImplemented` or `404 NoSuchBucket`.
