# The Android app: `make -C android apk` builds the build image if needed,
# then the Go core (AAR) and the debug APK into android/out/, all in podman.
# `make -C android release` builds the release APK, signed with the key in
# android/signing/ (README.md), and checks its signature with apksigner.

PODMAN       ?= podman
IMAGE        ?= localhost/elpan-satellite-android-build:2
BASE_VERSION := $(shell sed -n 's/^BASE_VERSION *:= *//p' ../Makefile)
GIT_REV      := $(shell git rev-parse --short HEAD 2>/dev/null)
VERSION      ?= $(BASE_VERSION)$(if $(GIT_REV),-g$(GIT_REV))
# versionCode must grow with every release, or phones refuse the update:
# it is 100 and the number of commits on the branch, which only grows on main
# (never rewritten). The 100 is for the releases made before this
# repository's history began, which went up to 42. Releases are built from
# main; scripts/publish.sh refuses an APK whose versionCode is not above the
# published one.
VERSION_CODE ?= $(shell echo $$((100 + $$(git rev-list --count HEAD 2>/dev/null || echo 0))))
RUN           = $(PODMAN) run --rm -e VERSION=$(VERSION) -e VERSION_CODE=$(VERSION_CODE) \
                -v $(CURDIR)/..:/src -w /src/android

.PHONY: apk release test image clean

apk: image
	mkdir -p out .cache
	$(RUN) $(IMAGE) ./build.sh

# The release key is in android/signing/ (gitignored; README.md). It is
# reached through the source mount at build time only, never copied into
# an image (.containerignore keeps it out of the image's build context).
release: image
	@test -f signing/release.jks -a -f signing/release.properties || { echo "android/signing/release.jks or release.properties is missing (README.md, release signing)" >&2; exit 1; }
	@test -z "$$(git ls-files signing)" || { echo "android/signing/ is tracked by git: remove it from the index (git rm --cached) before anything else" >&2; exit 1; }
	@git check-ignore -q signing/release.jks && git check-ignore -q signing/release.properties || { echo "android/signing/ is not gitignored" >&2; exit 1; }
	@git diff --quiet HEAD -- .. || { echo "uncommitted changes: a release is built from a commit" >&2; exit 1; }
	mkdir -p out .cache
	$(RUN) -e GRADLE_TASK=assembleRelease $(IMAGE) ./build.sh

# The Go side's host tests (platform/android in the core, mobile/).
test:
	cd .. && go vet ./platform/android ./satellite && go test ./platform/android ./satellite
	cd ../mobile && go vet . && go test .

image:
	$(PODMAN) image exists $(IMAGE) || $(PODMAN) build -t $(IMAGE) -f Containerfile .

clean:
	rm -rf out app/build app/libs/satellite.aar .gradle
