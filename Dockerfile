# ebook_sync online: the app and the Kobo's sync endpoint on one port, behind
# a password (ebsync host). See docs/ONLINE.md.
#
#   docker build -t ebook_sync .
#   docker run -p 8080:8080 -v ebsync-data:/data \
#     -e EBSYNC_PUBLIC_URL=https://books.example.com -e EBSYNC_PASSWORD=... ebook_sync
#
# It needs BuildKit: Docker 23 or later, or Docker Compose v2. The program is
# compiled on the builder's own processor for the image's, so an image for
# another processor builds as fast and needs no emulation:
#
#   docker buildx build --platform linux/arm64 -t ebook_sync .

FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
# go.mod points at a module in this folder.
COPY third_party ./third_party
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
ARG VERSION=dev
ARG TARGETOS
ARG TARGETARCH
ARG TARGETVARIANT
# Pure Go (SQLite included), so the binary needs no C library.
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH GOARM=${TARGETVARIANT#v} \
    go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/ebsync ./cmd/ebsync

# Alpine's base image has the CA certificates (ca-certificates-bundle) that
# the program needs to reach the Kobo store and to check its own https
# address.
FROM alpine:3
COPY --from=build /out/ebsync /usr/local/bin/ebsync
COPY LICENSE THIRD-PARTY-NOTICES.txt /usr/share/licenses/ebook_sync/
# The library: keep /data on a volume. The program runs as root because
# volumes on most hosts (Fly.io, Railway) are mounted owned by root.
ENV EBSYNC_DATA=/data PORT=8080
VOLUME /data
EXPOSE 8080
HEALTHCHECK --interval=1m --timeout=5s --start-period=10s \
  CMD wget -qO /dev/null "http://127.0.0.1:${PORT}/healthz" || exit 1
ENTRYPOINT ["ebsync"]
CMD ["host"]
