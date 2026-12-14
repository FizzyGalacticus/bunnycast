# Two images come from this file:
#
#   default (FROM scratch): just the static binary. No transcoding.
#   --target vaapi:         Alpine with ffmpeg and Intel VA-API drivers, for
#                           re-encoding streams on a machine with a GPU.
#
# The build stage runs on the build machine's own platform and cross-compiles
# for the target, so multi-arch builds don't need emulation. BUILDPLATFORM,
# TARGETOS and TARGETARCH are set by BuildKit; the defaults cover the legacy
# builder.
ARG BUILDPLATFORM=linux/amd64
FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS build
WORKDIR /src

# Download modules in their own layer so code changes reuse the cache.
COPY go.mod go.sum ./
RUN go mod download

COPY cmd ./cmd
COPY internal ./internal

ARG TARGETOS=linux
ARG TARGETARCH=amd64
ARG VERSION=dev
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" \
      -o /out/bunnycast ./cmd/bunnycast \
 && mkdir -p /out/data /out/tmp \
 && chmod 1777 /out/tmp

# ---------------------------------------------------------------------------
# Transcoding image. i965 covers Intel Gen 5-9 (e.g. Skylake); iHD covers
# Gen 8 and newer. libva picks one automatically, or set LIBVA_DRIVER_NAME.
FROM alpine:3 AS vaapi
ARG TARGETARCH=amd64
RUN apk add --no-cache ffmpeg libva-utils \
 && if [ "$TARGETARCH" = "amd64" ]; then apk add --no-cache libva-intel-driver intel-media-driver; fi
COPY --from=build /out/bunnycast /usr/local/bin/bunnycast
COPY --from=build --chown=65534:65534 /out/data /data
ENV BUNNYCAST_DATA_DIR=/data \
    BUNNYCAST_TRANSCODE_HW=vaapi
VOLUME /data
# Give this user access to /dev/dri with the render group's ID, e.g.
# docker run --group-add "$(getent group render | cut -d: -f3)".
USER 65534:65534
EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s CMD ["bunnycast", "-healthcheck"]
ENTRYPOINT ["bunnycast"]

# ---------------------------------------------------------------------------
# Default image. The binary embeds the UI and CA roots, and SQLite is pure
# Go, so it needs nothing else at runtime.
FROM scratch
COPY --from=build /out/bunnycast /bunnycast
COPY --from=build --chown=65534:65534 /out/data /data
COPY --from=build /out/tmp /tmp
ENV BUNNYCAST_DATA_DIR=/data
VOLUME /data
USER 65534:65534
EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=5s --start-period=5s CMD ["/bunnycast", "-healthcheck"]
ENTRYPOINT ["/bunnycast"]
