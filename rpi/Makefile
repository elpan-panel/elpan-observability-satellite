# The Raspberry Pi appliance images (README.md). Everything runs in a pinned
# Alpine container with podman: nothing is installed on this machine, no
# root, no emulation.
#
#   make image ARCH=armhf                          a generic image: the endpoint goes in satellite.conf
#   make image ARCH=armhf ENDPOINT=https://obs.example.net   one with its endpoint built in
#   make images [ENDPOINT=…]         both architectures
#   make check ARCH=armhf            inspect a built image again
#   make test                        the scripts against a fake card (x86_64)
#   make test-lab                    the identity on a fake card against the lab's obs

include alpine.conf

ARCH      ?= armhf
# The central server built into the image; empty (the default) makes a
# generic image, which waits for ELPAN_SATELLITE_ENDPOINT in satellite.conf.
ENDPOINT  ?=
PODMAN    ?= podman
BASE_VERSION := $(shell sed -n 's/^BASE_VERSION *:= *//p' ../Makefile)
GIT_REV   := $(shell git rev-parse --short HEAD 2>/dev/null)
GIT_DIRTY := $(shell git status --porcelain -- . 2>/dev/null | grep -q . && echo -dirty)
VERSION   ?= $(BASE_VERSION)$(if $(GIT_REV),-g$(GIT_REV))$(GIT_DIRTY)
# A satellite binary of your own (make -C .. cross; dist/...) in place of
# the published image's, as a path under the repository.
SATELLITE_BIN ?=
SATELLITE_VERSION ?=
EXTRA_PACKAGES ?=
LAB_ENDPOINT ?= https://obs.lab.test
# The elpan-dev lab CA (from the main checkout or a worktree under repo/.worktrees).
LAB_CA    ?= $(firstword $(wildcard ../../../var/ca/rootCA.pem ../../../../var/ca/rootCA.pem))

NAME      = elpan-satellite-rpi-$(ARCH)-$(VERSION)
RUN       = $(PODMAN) run --rm --pull=missing

.PHONY: image images check test test-lab clean

image:
	mkdir -p .cache out
	$(RUN) -v $(CURDIR):/src:ro -v $(CURDIR)/.cache:/cache -v $(CURDIR)/out:/out \
		$(if $(SATELLITE_BIN),-v $(abspath $(SATELLITE_BIN)):/bin-in/elpan-satellite:ro) \
		-e ARCH=$(ARCH) -e ENDPOINT=$(ENDPOINT) -e VERSION=$(VERSION) \
		-e EXTRA_PACKAGES="$(EXTRA_PACKAGES)" -e SATELLITE_VERSION=$(SATELLITE_VERSION) \
		$(if $(SATELLITE_BIN),-e SATELLITE_BIN=/bin-in/elpan-satellite) \
		$(BUILD_IMAGE) sh /src/build.sh
	$(MAKE) check ARCH=$(ARCH) VERSION=$(VERSION) ENDPOINT=$(ENDPOINT)

images:
	$(MAKE) image ARCH=armhf
	$(MAKE) image ARCH=aarch64

check:
	$(RUN) -v $(CURDIR):/src:ro -v $(CURDIR)/out:/out:ro \
		-e ARCH=$(ARCH) -e ENDPOINT=$(ENDPOINT) -e EXTRA_PACKAGES="$(EXTRA_PACKAGES)" \
		$(BUILD_IMAGE) sh /src/test/inspect.sh /out/$(NAME).img.xz

test:
	$(RUN) --cap-add SYS_ADMIN -v $(CURDIR):/src:ro $(BUILD_IMAGE) sh /src/test/scripts.sh

test-lab:
	$(RUN) --cap-add SYS_ADMIN --network host -v $(CURDIR):/src:ro -v $(abspath $(LAB_CA)):/lab-ca.pem:ro \
		-e LAB_ENDPOINT=$(LAB_ENDPOINT) $(BUILD_IMAGE) sh /src/test/lab.sh

clean:
	rm -rf out
