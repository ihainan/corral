# Build the web UI, then a static Go binary that embeds it. Everything that
# runs commands runs on the build machine (BUILDPLATFORM), so images for other
# architectures (linux/arm64) build without emulation.
FROM --platform=$BUILDPLATFORM node:22-alpine AS web
WORKDIR /src/web
RUN corepack enable
COPY web/package.json web/pnpm-lock.yaml ./
RUN pnpm install --frozen-lockfile
COPY web/ ./
RUN pnpm run build

FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=web /src/web/dist ./web/dist
ARG VERSION=dev
ARG RELEASE
ARG COMMIT=
ARG BUILDARCH TARGETOS TARGETARCH
RUN case "${RELEASE}" in ''|*[!0-9]*) echo "RELEASE build-arg must be a positive integer (e.g. git log -1 --format=%ct)" >&2; exit 1 ;; esac \
 && [ "${RELEASE}" -gt 0 ] || { echo "RELEASE build-arg must be > 0" >&2; exit 1; } \
 && CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags "-s -w -X main.version=${VERSION} -X main.commit=${COMMIT}" -o /corral ./cmd/corral \
 && mkdir -p /corrald/linux-amd64 /corrald/linux-arm64 \
 && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "-s -w -X main.version=${VERSION} -X main.release=${RELEASE} -X main.commit=${COMMIT}" -o /corrald/linux-amd64/corrald ./cmd/corrald \
 && CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "-s -w -X main.version=${VERSION} -X main.release=${RELEASE} -X main.commit=${COMMIT}" -o /corrald/linux-arm64/corrald ./cmd/corrald \
 && /corrald/linux-${BUILDARCH}/corrald manifest --bind-dir /corrald > /corrald/manifest.json

# Download and SHA-256 verify pinned official herdr binaries for one-click host installation.
FROM --platform=$BUILDPLATFORM alpine:3.24 AS herdr
RUN apk add --no-cache curl ca-certificates
COPY scripts/fetch-herdr.sh /tmp/fetch-herdr.sh
RUN sh /tmp/fetch-herdr.sh --out /herdr

# The image's user, time zones and data folder, made here too (files only).
FROM --platform=$BUILDPLATFORM alpine:3.24 AS root
RUN apk add --no-cache tzdata && adduser -D -H -u 10001 corral && install -d -m 0700 -o corral -g corral /data

FROM alpine:3.24
COPY --from=root /etc/passwd /etc/group /etc/
COPY --from=root /usr/share/zoneinfo /usr/share/zoneinfo
COPY --from=root --chown=10001:10001 /data /data
RUN chmod 0700 /data
COPY --from=build /corral /usr/local/bin/corral
COPY --from=build /corrald /usr/local/share/corral/corrald
COPY --from=herdr /herdr /usr/local/share/corral/herdr
USER corral
ENV CORRAL_LISTEN=0.0.0.0:8080 CORRAL_DATA_DIR=/data CORRAL_CORRALD_DIR=/usr/local/share/corral/corrald CORRAL_HERDR_DIR=/usr/local/share/corral/herdr
VOLUME /data
EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
  CMD h="${CORRAL_LISTEN%:*}"; p="${CORRAL_LISTEN##*:}"; [ -n "$p" ] && [ "$p" != "$CORRAL_LISTEN" ] || p=8080; case "$h" in ""|0.0.0.0|"[::]"|"*") h=127.0.0.1 ;; esac; http_proxy="" HTTP_PROXY="" wget -q -T 3 -O /dev/null "http://${h}:${p}/healthz"
LABEL org.opencontainers.image.source=https://github.com/ihainan/corral org.opencontainers.image.licenses=Apache-2.0
ENTRYPOINT ["/usr/local/bin/corral"]
CMD ["serve"]
