# elpan-satellite: build, test, cross-compile, image.

BASE_VERSION := 0.1.0
GIT_REV      := $(shell git rev-parse --short HEAD 2>/dev/null)
VERSION      ?= $(BASE_VERSION)$(if $(GIT_REV),-g$(GIT_REV))
IMAGE        ?= ghcr.io/elpan-panel/elpan-satellite
GOLANG_IMAGE ?= docker.io/library/golang:1.26-alpine
PLATFORMS    ?= linux/amd64,linux/arm64,linux/arm/v6
PODMAN       ?= podman

PKG     := github.com/elpan-panel/elpan-observability-satellite
LDFLAGS := -s -w -X $(PKG)/version.Version=$(VERSION)
GOBUILD := CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)"

.PHONY: build test cross image image-multiarch push clean

build:
	$(GOBUILD) -o elpan-satellite ./cmd/elpan-satellite

test:
	go vet ./...
	go test ./...

# The binary for every image platform, to prove each one builds.
cross:
	mkdir -p dist
	GOOS=linux GOARCH=amd64          $(GOBUILD) -o dist/elpan-satellite-linux-amd64 ./cmd/elpan-satellite
	GOOS=linux GOARCH=arm64          $(GOBUILD) -o dist/elpan-satellite-linux-arm64 ./cmd/elpan-satellite
	GOOS=linux GOARCH=arm GOARM=6    $(GOBUILD) -o dist/elpan-satellite-linux-armv6 ./cmd/elpan-satellite

# The image for this machine's platform.
image:
	$(PODMAN) build --build-arg GOLANG_IMAGE=$(GOLANG_IMAGE) --build-arg VERSION=$(VERSION) \
		-t $(IMAGE):$(VERSION) -t $(IMAGE):latest -f Containerfile .

# A multi-arch manifest list (cross-compiled; no emulation needed). Not pushed.
# Whatever holds the tag already (a manifest, or a single-platform image from
# `make image`) is replaced.
image-multiarch:
	-$(PODMAN) manifest rm $(IMAGE):$(VERSION) 2>/dev/null
	-$(PODMAN) rmi $(IMAGE):$(VERSION) 2>/dev/null
	$(PODMAN) build --platform $(PLATFORMS) --build-arg GOLANG_IMAGE=$(GOLANG_IMAGE) \
		--build-arg VERSION=$(VERSION) --manifest $(IMAGE):$(VERSION) -f Containerfile .

# Publish the manifest list as $(VERSION) and latest (needs `podman login
# ghcr.io` with a token that may write packages).
push: image-multiarch
	$(PODMAN) manifest push --all $(IMAGE):$(VERSION) docker://$(IMAGE):$(VERSION)
	$(PODMAN) manifest push --all $(IMAGE):$(VERSION) docker://$(IMAGE):latest

clean:
	rm -rf elpan-satellite dist
