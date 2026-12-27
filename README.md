# misskey-files-proxy

A standalone Go service that takes over serving `/files/*` from Misskey's own
Node process, then lets you migrate the underlying bytes to Cloudflare R2
(or any S3-compatible store) without breaking any already-issued `/files/:key`
URL.

It never writes to Misskey's Postgres database and never deletes anything under
Misskey's `./files` directory. Its own migration progress lives in a separate
SQLite database it fully owns.

## How it decides what to do with a request

For `GET/HEAD /files/:key`:

1. Look up `:key` in its own SQLite state store. If it's there, the key has
   already been migrated: **302** to its R2 public URL, as long as the
   `drive_file` row still exists (a deleted file stops redirecting and answers
   **404** instead; the next `mfp-migrate` run deletes the orphaned R2 object
   and its state record). If Postgres cannot be reached to check, the redirect
   still happens, so migrated files stay available while the database is down.
   The 302 itself carries the same CSP and `nosniff` headers as local
   responses; the object response at the R2 public URL does not, so set
   `X-Content-Type-Options: nosniff` and a restrictive
   `Content-Security-Policy` on the R2 custom domain as well.
2. Otherwise, look up `:key` against Misskey's `drive_file` table
   (`accessKey`/`thumbnailAccessKey`/`webpublicAccessKey`).
   - No match: **404** + a placeholder image.
   - Match, but `storedInternal = false`: **204** (this covers Misskey's own
     built-in object-storage uploads and remote/federated proxy files — both
     out of scope here, see "Known limitations" below).
   - If `upstream` is configured, both of the cases above are instead
     reverse-proxied to Misskey itself, unchanged, so it answers them exactly
     as it would without this tool in front (e.g. fetching a remote file's
     `uri` on the fly).
   - Match, `storedInternal = true`: stream the file straight from
     `<filesDir>/:key`, with the same Content-Type/Content-Disposition/
     Cache-Control/Range behavior Misskey's own file server would produce.

`/files/app-default.jpg` and `/files/:key/*` are also handled, mirroring
Misskey's own routes (a fixed placeholder, and a 301 to the canonical
`/files/:key` respectively).

## Building

```sh
go build -o mfp-server ./cmd/server
go build -o mfp-migrate ./cmd/migrate
```

### Docker

Images are built by CI (`.github/workflows/ci.yml`) and published to GHCR on
every push to `master` (tagged `latest` and `sha-<commit>`) and on `vX.Y.Z`
tags (tagged with the matching semver). The image ships both binaries;
`mfp-server` is the default entrypoint.

```sh
docker pull ghcr.io/nananek/misskey-files-proxy:latest

# server
docker run -d --name misskey-files-proxy \
  -v /path/to/config.yaml:/etc/misskey-files-proxy/config.yaml:ro \
  -v /path/to/misskey/files:/files:ro \
  -v misskey-files-proxy-state:/state \
  -p 127.0.0.1:8081:8081 \
  ghcr.io/nananek/misskey-files-proxy:latest

# migrate (override the entrypoint)
docker run --rm \
  -v /path/to/config.yaml:/etc/misskey-files-proxy/config.yaml:ro \
  -v /path/to/misskey/files:/files:ro \
  -v misskey-files-proxy-state:/state \
  --entrypoint /usr/local/bin/mfp-migrate \
  ghcr.io/nananek/misskey-files-proxy:latest \
  -config /etc/misskey-files-proxy/config.yaml -dry-run
```

Make sure `filesDir`/`statePath` in the mounted config match the paths you
bind-mounted into the container (`/files` and somewhere under `/state` above).

The first image push creates the GHCR package as **private** by default even
though the repo is public; go to the package's settings on GitHub
(`https://github.com/users/nananek/packages/container/misskey-files-proxy/settings`)
and either link it to this repo or set visibility to public if you want
anonymous `docker pull` to work.

To build locally instead:

```sh
docker build -t misskey-files-proxy .
```

## Configuring

Copy `config.example.yaml` to `config.yaml` and fill it in (see comments
in that file), or set the equivalent environment variables — useful for
keeping secrets out of the config file:

| Env var | Overrides |
|---|---|
| `MFP_LISTEN_ADDR` | `listenAddr` |
| `MFP_LISTEN_SOCKET_MODE` | `listenSocketMode` |
| `MFP_FILES_DIR` | `filesDir` |
| `MFP_STATE_PATH` | `statePath` |
| `MFP_UPSTREAM` | `upstream` |
| `MFP_POSTGRES_DSN` | `postgres.dsn` |
| `MFP_R2_ACCOUNT_ID` | `r2.accountId` |
| `MFP_R2_ENDPOINT` | `r2.endpoint` |
| `MFP_R2_BUCKET` | `r2.bucket` |
| `MFP_R2_ACCESS_KEY_ID` | `r2.accessKeyId` |
| `MFP_R2_SECRET_ACCESS_KEY` | `r2.secretAccessKey` |
| `MFP_R2_KEY_PREFIX` | `r2.keyPrefix` |
| `MFP_R2_PUBLIC_BASE_URL` | `r2.publicBaseUrl` |

Grant the Postgres role used here `SELECT` only, on `drive_file` only:

```sql
CREATE ROLE misskey_files_proxy WITH LOGIN PASSWORD '...';
GRANT CONNECT ON DATABASE misskey TO misskey_files_proxy;
GRANT USAGE ON SCHEMA public TO misskey_files_proxy;
GRANT SELECT ON drive_file TO misskey_files_proxy;
```

## Stage 1: local serving

1. Run `mfp-server -config config.yaml` on the same host as Misskey, with
   `filesDir` pointing at (or bind-mounting) Misskey's real `./files`
   directory, read-only.
2. Apply `deploy/nginx.conf.example`'s `location /files/` block in front of
   it, and reload nginx.
3. Verify before fully cutting over:
   ```sh
   curl -i https://your.instance/files/app-default.jpg
   curl -i https://your.instance/files/<some real accessKey from your DB>
   ```
   Check headers and bytes match what Misskey itself used to serve for the
   same key.

At this point the R2 section of the config can be left with placeholder
values — the server never contacts R2 directly, it only needs
`r2.publicBaseUrl` to build a redirect URL once something is migrated, and
until you run `mfp-migrate` nothing will be.

## Stage 2: migrating to R2

`mfp-migrate` scans `drive_file` for `storedInternal = true` rows and uploads
each physical key it finds on disk to R2, recording progress in the SQLite
state store as it goes. It's safe to re-run: already-migrated keys are
skipped, and it never touches Misskey's database or deletes local files.

Each pass also reconciles the state store against `drive_file`: when a
migrated key is no longer referenced by any `drive_file` row (file deleted,
account deleted, moderation removal), `mfp-migrate` deletes that object from R2
and removes the state record, so the public R2 URL stops serving the removed
bytes. If Postgres cannot be queried for a key during reconciliation, the
object is left untouched until a later run can confirm the row is gone.

```sh
# See what would happen first:
mfp-migrate -config config.yaml -dry-run

# Then actually upload:
mfp-migrate -config config.yaml
```

Run it again periodically (cron, systemd timer, ...) to sweep up newly
uploaded files, since Misskey keeps writing new ones to local disk unless
you separately reconfigure Misskey's own `useObjectStorage` setting — that's
an independent decision from this tool and out of scope here.

Once a key is recorded as migrated, `mfp-server` will 302 requests for it to
`<publicBaseUrl>/<r2Key>` instead of reading local disk.

### Freeing disk space

`mfp-migrate` intentionally does **not** delete local files under
`filesDir` (it does delete R2 objects and state records for keys whose
`drive_file` row is gone, as described above). Once you've spot checked that
migrated keys serve correctly from R2 (and are comfortable with however long a
retention window you want), deleting the corresponding files under `filesDir`
is a separate, deliberate, manual step — this tool has no automated local-file
cleanup path, on purpose.

## Known limitations (deliberately out of scope)

- **Remote/federated proxy files** (`isLink = true`, `storedInternal = false`,
  served by downloading `uri` on the fly): treated the same as any other
  `storedInternal = false` row, i.e. a 204. Misskey's own live-download-and-
  proxy behavior for these is not reimplemented; set `upstream` to have
  Misskey answer them instead.
- **Misskey's built-in `useObjectStorage` feature**: not read, not written,
  not coordinated with. Rows already using it look like any other
  `storedInternal = false` row to this tool (204). The R2 bucket/prefix this
  tool uses should be kept separate from whatever bucket that feature might
  be pointed at.
- This tool never writes to `drive_file`.
