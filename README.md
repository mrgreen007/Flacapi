# FLAC API HTTP Service (v2)

A lightweight, robust Go HTTP service wrapping the upstream **Mornye** Rust download & extension engine (`mornye-desktop`). This service exposes clean REST endpoints over the Mornye backend, making FLAC/ALAC/Hi-Res search, metadata, lyrics, and download pipelines accessible to web frontends, scripts, and external clients.

---

## 🚀 Features

- **Mornye Rust Engine (`mornye-desktop`)**: Powered by the upstream QuickJS/`rquickjs` extension runtime (`signedSession@3`, `preparedContext@1`, `downloadSegments@1`, `patternedFileTransform@1`), native FLAC tag/cover embedding, and `PlatformResolverChain` (Song.link Web, UniTune, MusicBrainz, Squigly).
- **Asynchronous Background Pipeline**: Translates download requests into non-blocking async tasks with real-time progress and delta polling (`bytes_received`, `bytes_total`, `speed_mbps`, `stage`, `progress`).
- **Isolated Staging & Auto-Cleanup**: Stages downloads in isolated per-job directories under `os.TempDir()/mornye_staging/` with directory grants, delivers finalized files over HTTP, and deletes served files immediately upon completion.
- **Lossless Verification & Transcoding**: Verifies lossless streams post-download via `ffprobe` and optionally transcodes lossless ALAC `.m4a` into `.flac` (`FORCE_FLAC`).
- **Encrypted Extension Settings & Dynamic Store Sync**: Persists extension settings encrypted via `FLACAPI_MASTER_KEY` (or auto-generated `data/.master_key`) and optionally auto-updates JS extensions from `mornyeapp/Mornye-Extension`.
- **Automated Retention Sweeper**: Background ticker sweeps expired completed/failed download tasks and files after `FLACAPI_RETENTION_HOURS`.

---

## 🛠 Prerequisites

- **Go**: Version `1.26` or higher.
- **Rust**: Version `1.100.1` (matching `internal/rust_backend/rust-toolchain.toml`) + C/C++ build tools (MSVC on Windows; `build-essential`, `pkg-config`, `clang`, and `libclang-dev` on Linux) to compile `mornye-desktop`.
- **FFmpeg / FFprobe**: Required on `PATH` for codec verification, ALAC-to-FLAC transcoding, and non-FLAC tagging.
- **Docker**: Multi-stage build compiles both `libmornye_desktop.so` and `flacapi` with `ffmpeg` included.

---

## 🏃 Getting Started

### Option 1: Native Build (Windows / Linux / macOS)

1. **Build the Mornye Rust desktop library**:
   ```powershell
   Push-Location internal/rust_backend
   cargo build --release --locked -p mornye-desktop
   Pop-Location
   ```
2. **Build and run the Go HTTP server**:
   ```powershell
   go build -o flacapi ./cmd/server
   .\flacapi
   ```
   On Linux/macOS, ensure `CGO_ENABLED=1` when building Go and either install `libmornye_desktop.so` to `/usr/local/lib` or keep it at `internal/rust_backend/target/release/libmornye_desktop.so` (or set `FLACAPI_MORNYE_LIB`).

   The server listens on port `8080`.

### Option 2: Docker / Docker Compose

```bash
docker compose up --build
```

---

## 🔄 Syncing Submodules & Engine

This project uses a vendored copy of the Rust backend (`internal/rust_backend`, from `mornyeapp/Mornye`) and an `extensions` submodule (`mornyeapp/Mornye-Extension`). Keep them updated using the sync scripts:

> [!WARNING]
> **Read-Only Directories**: The `extensions` and `internal/rust_backend` directories are managed by upstream remote repositories. **Do not modify files inside these folders manually.** Any local changes will be overwritten during sync updates.

### On Windows (PowerShell):
```powershell
# Sync Extensions
.\scripts\sync-extensions.ps1

# Sync Rust Backend (from mornyeapp/Mornye)
.\scripts\sync-rust-backend.ps1
```

### On Linux / WSL / Git Bash:
```bash
# Sync Extensions
sh ./scripts/sync-extensions.sh

# Sync Rust Backend (from mornyeapp/Mornye)
sh ./scripts/sync-rust-backend.sh
```

---

## 📋 API Endpoints (v2)

For full request/response schemas and integration examples, see **[API.md](./API.md)**.

### 🏥 System & Auth
- **`GET /health`** — Server health check and upstream `api.zarz.moe/v1/health` status.
- **`GET/POST /api/v1/auth/callback`** — Completes `mornye://session-grant` verification challenges or `mornye://callback` OAuth handshakes.

### 📥 Downloads & Progress
- **`POST /api/v1/download/strategy`** — Queue an async download across enabled download extensions. Returns `itemId` immediately (`202 Accepted`).
- **`GET /api/v1/download/progress?itemId=<itemId>`** — Poll task status, progress percentage, transfer metrics, errors, and any active `pending_auth` challenges.
- **`GET /api/v1/download/progress/delta?since=<seq>`** — Retrieve incremental progress updates and removals since sequence `<seq>`.
- **`GET /api/v1/download/file?itemId=<itemId>`** — Stream the finalized audio file and purge it from disk upon delivery.
- **`POST /api/v1/download/item/clear`** — Clear progress state for `{ "itemId": "..." }`.
- **`POST /api/v1/download/item/cancel`** — Cancel an active download `{ "itemId": "..." }`.

### 🎵 Search, Catalog & Lyrics
- **`POST /api/v1/search`** — Search an extension catalog (`service`, `query`, `options`).
- **`POST /api/v1/catalog/availability`** — Resolve cross-platform track links (`spotifyId` / `isrc`).
- **`POST /api/v1/catalog/resolve-id`** — Convert a Spotify track/album ID to Deezer metadata.
- **`POST /api/v1/catalog/metadata`** — Fetch track/album/artist/playlist metadata from a provider.
- **`POST /api/v1/catalog/resolve-url`** — Resolve a supported music service URL via extension URL handlers.
- **`POST /api/v1/lyrics/get`** — Retrieve synchronized LRC lyrics (`spotifyId`, `trackName`, `artistName`, `durationMs`).

---

## 🔒 Environment Variables

| Variable | Description | Default |
|----------|-------------|---------|
| `FLACAPI_CONVERSION_STRATEGY` | Set to `FORCE_FLAC` to transcode lossless ALAC `.m4a` to `.flac`. | `ORIGINAL` |
| `FLACAPI_AUTO_UPDATE_EXTENSIONS` | Synchronize JS extensions with `Mornye-Extension` on startup. | `true` |
| `FLACAPI_EXTENSION_STORE_URL` | Override extension registry GitHub repo or raw `registry.json` URL. | `https://github.com/mornyeapp/Mornye-Extension` |
| `FLACAPI_PROVIDER_PRIORITY` | Comma-separated download provider fallback priority. | `tidal-web,qobuz-web,deezer,amazon,beatport,ytmusic-spotiflac,soundcloud,jiosaavn` |
| `FLACAPI_MASTER_KEY` | 32-byte base64 encryption key for extension settings/credentials. | Auto-generated in `data/.master_key` |
| `FLACAPI_ALLOW_PRIVATE_NETWORK` | Set to `true` to allow local/private custom endpoints (e.g. Jellyfin / local `hifi-api`). | `false` |
| `FLACAPI_TIDAL_MIRROR_URL` | Custom Tidal download API URL (`tidal-web.downloadApiUrl`). | (Extension default) |
| `FLACAPI_TIDAL_TOKEN` | Custom Tidal public client token (`tidal-web.publicToken`). | (Extension default) |
| `FLACAPI_TIDAL_CUSTOM_ENDPOINT` | Self-hosted `hifi-api` base URL for `tidal-web`. | (Empty) |
| `FLACAPI_QOBUZ_CUSTOM_ENDPOINT` | Self-hosted `qobuz-rest-api` base URL for `qobuz-web`. | (Empty) |
| `FLACAPI_QOBUZ_CUSTOM_API_KEY` | Optional `X-API-Key` for `qobuz-web` custom endpoint. | (Empty) |
| `FLACAPI_AMAZON_CUSTOM_ENDPOINT` | Self-hosted Amazon Music API base URL for `amazon`. | (Empty) |
| `FLACAPI_AMAZON_CUSTOM_TOKEN` | Session JWT bearer token for `amazon` custom endpoint. | (Empty) |
| `FLACAPI_RETENTION_HOURS` | Hours completed/failed download tasks & files are retained before cleanup. | `2` |
| `FLACAPI_MORNYE_LIB` | Explicit path to `mornye_desktop.dll` / `libmornye_desktop.so` / `.dylib`. | Auto-detected |

---

## 🧼 Linting & CI/CD

Run linters locally (`.golangci.yml` excludes vendored `internal/rust_backend`):

```bash
golangci-lint run
```

GitHub Actions workflows in `.github/workflows/` automatically lint, build `mornye-desktop`, run `go test ./...`, and publish multi-arch Docker images on `v*` tags.

---

## 📄 License

This project is licensed under the MIT License — see the [LICENSE](LICENSE) file for details.
