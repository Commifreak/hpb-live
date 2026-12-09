# syntax=docker/dockerfile:1
FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS build
ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/hpb-live ./cmd/hpb-live \
 && mkdir -p /out/data

FROM scratch
COPY --from=build /out/hpb-live /hpb-live
COPY --from=build --chown=1000:122 /out/data /data
# Same UID and GID as the processes in the AIO Talk container (user and group
# "eturnal"): the UID is needed for /proc/<pid>/fd, UID and GID together for
# /proc/<pid>/root (config patching) and /proc/<pid>/environ.
USER 1000:122
ENV DATA_DIR=/data \
    LISTEN=:8090
VOLUME /data
EXPOSE 8090
HEALTHCHECK --interval=30s --timeout=5s --start-period=30s CMD ["/hpb-live", "healthcheck"]
ENTRYPOINT ["/hpb-live"]
LABEL org.opencontainers.image.title="hpb-live" \
      org.opencontainers.image.description="Live dashboard for the Nextcloud Talk High Performance Backend (AIO Talk container)" \
      org.opencontainers.image.source="https://github.com/commifreak/hpb-live"
