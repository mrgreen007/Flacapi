# ---- Rust backend stage ----
FROM rust:bookworm AS rust-builder
WORKDIR /app/internal/rust_backend

RUN apt-get update && apt-get install -y --no-install-recommends build-essential pkg-config clang libclang-dev && rm -rf /var/lib/apt/lists/*

COPY internal/rust_backend ./
RUN cargo build --release --locked -p mornye-desktop


# ---- Go build stage ----
FROM golang:1.26-bookworm AS go-builder
WORKDIR /app

COPY go.mod go.sum ./
RUN go mod download

COPY cmd ./cmd
COPY internal/api ./internal/api
COPY internal/backend ./internal/backend

RUN CGO_ENABLED=1 go build -ldflags="-s -w" -o bin/flacapi ./cmd/server


# ---- Runtime stage ----
FROM debian:bookworm-slim

RUN apt-get update && apt-get install -y --no-install-recommends ffmpeg ca-certificates && rm -rf /var/lib/apt/lists/*

RUN groupadd -r app && useradd -r -g app -m app
WORKDIR /app

COPY --from=go-builder /app/bin/flacapi ./flacapi
COPY --from=rust-builder /app/internal/rust_backend/target/release/libmornye_desktop.so /usr/local/lib/libmornye_desktop.so
COPY extensions ./extensions

RUN ldconfig && mkdir -p data downloads && chown -R app:app data downloads /app

USER app
EXPOSE 8080

ENV FLACAPI_CONVERSION_STRATEGY=ORIGINAL
ENV FLACAPI_AUTO_UPDATE_EXTENSIONS=true
ENV FLACAPI_EXTENSION_STORE_URL=
ENV FLACAPI_PROVIDER_PRIORITY=
ENV FLACAPI_ALLOW_PRIVATE_NETWORK=false
ENV FLACAPI_TIDAL_MIRROR_URL=
ENV FLACAPI_TIDAL_TOKEN=
ENV FLACAPI_TIDAL_CUSTOM_ENDPOINT=
ENV FLACAPI_QOBUZ_CUSTOM_ENDPOINT=
ENV FLACAPI_QOBUZ_CUSTOM_API_KEY=
ENV FLACAPI_AMAZON_CUSTOM_ENDPOINT=
ENV FLACAPI_AMAZON_CUSTOM_TOKEN=
ENV FLACAPI_RETENTION_HOURS=2

ENTRYPOINT ["./flacapi"]
