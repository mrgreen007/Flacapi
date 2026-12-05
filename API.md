# FLAC API HTTP Service — v2 API Reference

This document describes the **v2** HTTP API exposed by Flacapi over the Mornye `rust_backend` (`mornye-desktop`) and `Mornye-Extension` runtime.

> [!NOTE]
> **v2 Breaking Changes**:
> - Built-in Go downloaders and `use_extensions: false` were removed; all searches and downloads run through Mornye JS extensions.
> - `apple-music` is now a `metadata_provider` + `lyrics_provider` only (passing `"service": "apple-music"` to `/api/v1/download/strategy` returns `400 Bad Request`).
> - `pandora` was removed; `beatport`, `jiosaavn`, `jellyfin`, `bugs-music`, `melon-music`, and `genie-music` were added.
> - `POST /api/v1/download/item/init`, `POST /api/v1/download/item/finish`, and `POST /api/v1/catalog/availability/platform` were removed.
> - `POST /api/v1/catalog/availability` now returns `getTrackPlatformLinks`'s `{"platforms": {...}}` structure.
> - `GET/POST /api/v1/auth/callback` standardizes on `mornye://session-grant` and `mornye://callback` URLs.

---

## 1. Health Check

### `GET /health`
Verifies the server is online and proxies upstream status from `https://api.zarz.moe/v1/health`.

* **Response (`200 OK`)**:
  ```json
  {
    "status": "ok",
    "upstream": {
      "status": "ok"
    }
  }
  ```

---

## 2. Search & Downloads

### Custom Search via Extension — `POST /api/v1/search`
Queries a loaded extension's catalog directly.

* **Request Body**:
  ```json
  {
    "service": "tidal-web",
    "query": "Arijit Singh",
    "options": {
      "type": "track"
    }
  }
  ```
* **Response (`200 OK`)**: JSON array of track/album/artist/playlist objects returned by the extension.

### Download by Strategy — `POST /api/v1/download/strategy`
Starts an asynchronous download through Mornye's download planner and extension fallback chain.

* **Request Body**:
  ```json
  {
    "track_name": "Tum Hi Ho",
    "artist_name": "Arijit Singh",
    "album_name": "Aashiqui 2",
    "isrc": "QM22L1901797",
    "quality": "LOSSLESS",
    "service": "tidal-web",
    "use_fallback": true,
    "conversion_strategy": "FORCE_FLAC",
    "embed_metadata": true,
    "embed_lyrics": true
  }
  ```

#### Payload Parameters
| Field | Type | Required | Description | Default / Allowed |
| :--- | :--- | :--- | :--- | :--- |
| `track_name` | string | Conditional* | Track title. | Optional only if `isrc` is supplied |
| `artist_name` | string | Conditional* | Artist name. | Optional only if `isrc` is supplied |
| `album_name` | string | No | Album name for matching/tagging. | Optional |
| `isrc` | string | No | ISRC code for exact lookup & enrichment. | Optional |
| `quality` | string | No | Target audio quality. | `LOSSLESS` (`LOW`, `MEDIUM`, `HIGH`, `LOSSLESS`, `HI_RES`, `HI_RES_LOSSLESS`, or provider-specific IDs) |
| `service` | string | No | Preferred `download_provider` extension ID. | Download providers: `tidal-web`, `qobuz-web`, `deezer`, `amazon`, `beatport`, `ytmusic-spotiflac`, `soundcloud`, `jiosaavn`, `jellyfin` |
| `use_fallback` | boolean | No | Allow fallback to other download extensions on failure. | `true` |
| `conversion_strategy` | string | No | `ORIGINAL` preserves ALAC `.m4a`; `FORCE_FLAC` transcodes lossless `.m4a` to `.flac`. | `ORIGINAL` |
| `embed_metadata` | boolean | No | Embed tags and artwork. | `true` |
| `embed_lyrics` | boolean | No | Fetch and embed lyrics when available. | `true` |
| `item_id` | string | No | Custom client tracking ID. | Auto-generated (`dl-<timestamp>`) |

* **Response (`202 Accepted`)**:
  ```json
  {
    "success": true,
    "itemId": "dl-1716480000000",
    "status": "preparing"
  }
  ```

---

## 3. Progress Tracking & File Delivery

### Get Single Progress — `GET /api/v1/download/progress?itemId=<itemId>`
* **Response (`200 OK`)**:
  ```json
  {
    "item_id": "dl-1716480000000",
    "status": "downloading",
    "progress": 45.5,
    "bytes_received": 4553420,
    "bytes_total": 10000000,
    "speed_mbps": 12.4,
    "stage": "",
    "is_downloading": true
  }
  ```
* If an extension requires user verification (CAPTCHA), `pending_auth` is included:
  ```json
  {
    "item_id": "dl-1716480000000",
    "status": "failed",
    "progress": 0.0,
    "bytes_received": 0,
    "bytes_total": 0,
    "speed_mbps": 0.0,
    "is_downloading": false,
    "error": "verification_required: Verification required before download",
    "pending_auth": [
      {
        "extension_id": "tidal-web",
        "auth_url": "https://api.zarz.moe/v2/challenge?..."
      }
    ]
  }
  ```

### Get Progress Delta — `GET /api/v1/download/progress/delta?since=<seq>`
Returns incremental progress updates and removed item IDs since sequence `<seq>`.
```json
{
  "seq": 102,
  "reset": false,
  "items": {
    "dl-1716480000000": {
      "item_id": "dl-1716480000000",
      "bytes_total": 10000000,
      "bytes_received": 4820000,
      "progress": 48.2,
      "speed_mbps": 11.8,
      "is_downloading": true,
      "status": "downloading"
    }
  },
  "removed": ["dl-1716479999000"]
}
```

### Clear / Cancel Item
* **`POST /api/v1/download/item/clear`** — `{ "itemId": "..." }` → `{"success": true}`
* **`POST /api/v1/download/item/cancel`** — `{ "itemId": "..." }` → `{"success": true}`

### Retrieve Finalized File — `GET /api/v1/download/file?itemId=<itemId>`
Streams the completed audio file (`200 OK`, `application/octet-stream`, `Content-Disposition: attachment; filename="..."`) and removes the file and state entry from disk upon completion.
* `409 Conflict` if still in progress; `410 Gone` if failed; `404 Not Found` if unknown or already purged.

---

## 4. Auth Callback

### `GET` or `POST /api/v1/auth/callback`
Completes signed-session grants (`mornye://session-grant?grant=...&state=<extension_id>`) or OAuth callbacks (`mornye://callback?code=...&state=<extension_id>`).

* **GET Example**:
  ```bash
  GET /api/v1/auth/callback?url=mornye%3A%2F%2Fsession-grant%3Fcb_version%3Dv2grant%26state%3Dtidal-web%26grant%3Dgr_...
  ```
* **POST Example**:
  ```json
  {
    "url": "mornye://session-grant?cb_version=v2grant&state=tidal-web&grant=gr_..."
  }
  ```
* **Response (`200 OK`)**:
  ```json
  {
    "success": true,
    "message": "Successfully verified and loaded session keys for extension 'tidal-web'."
  }
  ```

---

## 5. Catalog, URL Resolution & Lyrics

### Cross-Platform Links — `POST /api/v1/catalog/availability`
Resolves cross-platform streaming links via Mornye's `PlatformResolverChain` (Song.link Web, UniTune, MusicBrainz, Squigly).
* **Request**: `{ "spotifyId": "4pt7mS6v697u697", "isrc": "QM22L1901797" }`
* **Response**:
  ```json
  {
    "platforms": {
      "tidal": "https://tidal.com/browse/track/...",
      "deezer": "https://www.deezer.com/track/...",
      "amazonMusic": "https://music.amazon.com/...",
      "qobuz": "https://open.qobuz.com/track/..."
    }
  }
  ```

### Spotify → Deezer ID Resolution — `POST /api/v1/catalog/resolve-id`
* **Request**: `{ "resourceType": "track", "spotifyId": "4pt7mS6v697u697" }`

### Provider Metadata — `POST /api/v1/catalog/metadata`
* **Request**: `{ "providerId": "tidal-web", "resourceType": "track", "resourceId": "12345678" }`

### Resolve Service URL — `POST /api/v1/catalog/resolve-url`
* **Request**: `{ "url": "https://tidal.com/browse/track/12345678" }`

### Get Lyrics — `POST /api/v1/lyrics/get`
* **Request**: `{ "spotifyId": "...", "trackName": "Tum Hi Ho", "artistName": "Arijit Singh", "durationMs": 262000 }`
* **Response**:
  ```json
  {
    "lyrics": "[00:10.50]Hum tere bin ab reh nahi sakte...",
    "source": "Musixmatch",
    "sync_type": "LINE_SYNCED",
    "instrumental": false
  }
  ```

---

## 6. End-to-End Flow Example

### Step 1: Health Check
```bash
curl -s http://localhost:8080/health
```

### Step 2: Search for a Track (or Resolve a URL)
```bash
curl -s -X POST http://localhost:8080/api/v1/search \
  -H "Content-Type: application/json" \
  -d '{"service":"tidal-web","query":"Tum Hi Ho Arijit Singh","options":{"type":"track"}}'
```

### Step 3: Start Async Download
```bash
curl -s -X POST http://localhost:8080/api/v1/download/strategy \
  -H "Content-Type: application/json" \
  -d '{
    "track_name": "Tum Hi Ho",
    "artist_name": "Arijit Singh",
    "album_name": "Aashiqui 2",
    "service": "tidal-web",
    "quality": "LOSSLESS",
    "use_fallback": true,
    "embed_metadata": true,
    "embed_lyrics": true
  }'
```
Returns:
```json
{"success":true,"itemId":"dl-1716480000000","status":"preparing"}
```

### Step 4: Poll Progress
```bash
curl -s "http://localhost:8080/api/v1/download/progress?itemId=dl-1716480000000"
```

* **If verification (CAPTCHA) is required**, `"status"` becomes `"failed"` with `"pending_auth"`:
  ```json
  {
    "item_id": "dl-1716480000000",
    "status": "failed",
    "error": "verification_required: Verification required before download",
    "pending_auth": [
      {
        "extension_id": "tidal-web",
        "auth_url": "https://api.zarz.moe/v2/challenge?id=..."
      }
    ]
  }
  ```
  1. Open `pending_auth[0].auth_url` in a browser and solve the challenge.
  2. Copy the resulting `mornye://session-grant?...` redirect URL and submit it:
     ```bash
     curl -s -X POST http://localhost:8080/api/v1/auth/callback \
       -H "Content-Type: application/json" \
       -d '{"url":"mornye://session-grant?cb_version=v2grant&state=...&grant=gr_..."}'
     ```
  3. Re-run **Step 3** (returns a new or reused `itemId`) and poll **Step 4** until `"status": "completed"` and `"progress": 100`.

### Step 5: Download Final Audio File
```bash
curl -OJ "http://localhost:8080/api/v1/download/file?itemId=dl-1716480000000"
```
This streams the audio file (`Content-Disposition: attachment; filename="..."`) and removes it from server storage upon completion.
