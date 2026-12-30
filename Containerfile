# elpan-satellite: a static binary FROM scratch, with the CA roots, the
# third-party licenses and a non-root user. Multi-arch without emulation: the build stage runs on the
# build machine and cross-compiles; the final stage only copies.
#
#   podman build -t ghcr.io/elpan-panel/elpan-satellite .
#   podman build --platform linux/amd64,linux/arm64,linux/arm/v6 \
#       --manifest ghcr.io/elpan-panel/elpan-satellite .
ARG GOLANG_IMAGE=docker.io/library/golang:1.26-alpine

FROM --platform=$BUILDPLATFORM ${GOLANG_IMAGE} AS build
ARG TARGETOS=linux
ARG TARGETARCH=amd64
ARG TARGETVARIANT=
ARG VERSION=0.1.0-dev
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN set -eu; \
    goarm=; \
    if [ "$TARGETARCH" = arm ]; then goarm="${TARGETVARIANT#v}"; goarm="${goarm:-6}"; fi; \
    CGO_ENABLED=0 GOOS="$TARGETOS" GOARCH="$TARGETARCH" GOARM="$goarm" \
      go build -trimpath \
        -ldflags "-s -w -X github.com/elpan-panel/elpan-observability-satellite/version.Version=$VERSION" \
        -o /out/usr/bin/elpan-satellite ./cmd/elpan-satellite; \
    mkdir -p /out/etc/ssl/certs /out/var/lib/elpan-satellite /out/usr/share/licenses/elpan-satellite; \
    cp /etc/ssl/certs/ca-certificates.crt /out/etc/ssl/certs/ca-certificates.crt; \
    cp LICENSE NOTICE /out/usr/share/licenses/elpan-satellite/; \
    cp -r third_party/licenses/. /out/usr/share/licenses/elpan-satellite/; \
    mkdir -p /out/usr/share/licenses/elpan-satellite/golang.org/go; \
    cp "$(go env GOROOT)/LICENSE" "$(go env GOROOT)/PATENTS" /out/usr/share/licenses/elpan-satellite/golang.org/go/; \
    echo 'elpan-satellite:x:65532:65532:elpan-satellite:/var/lib/elpan-satellite:/sbin/nologin' > /out/etc/passwd; \
    echo 'elpan-satellite:x:65532:' > /out/etc/group; \
    chown 65532:65532 /out/var/lib/elpan-satellite; \
    chmod 0700 /out/var/lib/elpan-satellite

FROM scratch
ARG VERSION=0.1.0-dev
COPY --from=build /out/ /
USER 65532:65532
ENV ELPAN_SATELLITE_STATE=/var/lib/elpan-satellite
VOLUME /var/lib/elpan-satellite
ENTRYPOINT ["/usr/bin/elpan-satellite"]
CMD ["run"]
LABEL org.opencontainers.image.title="elpan-satellite" \
      org.opencontainers.image.description="Elpan reachability satellite: probes every Elpan server from the network it runs on and reports to the central server" \
      org.opencontainers.image.source="https://github.com/elpan-panel/elpan-observability-satellite" \
      org.opencontainers.image.version="$VERSION"
