#!/bin/sh

# This file is part of Elpan software.
#
# (c) PT Elpan Solusi Digital <https://elpan.io>
#
# For the full copyright and license information, please view the LICENSE file
# that was distributed with this source code.

# Runs inside the build container (see Makefile): the Go core as an AAR
# (gomobile bind), then the APK (assembleDebug, or $GRADLE_TASK). Caches
# stay under android/.cache.
set -eu
: "${VERSION:=0.1.0-dev}"
: "${VERSION_CODE:=1}"
: "${GRADLE_TASK:=assembleDebug}"
export GOMODCACHE=/src/android/.cache/gomod GOCACHE=/src/android/.cache/gobuild \
       GRADLE_USER_HOME=/src/android/.cache/gradle ANDROID_USER_HOME=/src/android/.cache/android-user

mkdir -p /src/android/app/libs
cd /src/mobile
gomobile bind -target=android/arm64,android/arm -androidapi 26 \
	-javapkg id.elpan.satellite -trimpath \
	-ldflags "-s -w -X github.com/elpan-panel/elpan-observability-satellite/version.Version=${VERSION}" \
	-o /src/android/app/libs/satellite.aar .

# What is linked into it, for the app's licenses (LicenseTexts in
# app/build.gradle.kts): "go <version>", then "<module> <version>" each
libs=/src/android/app/libs
unzip -p "$libs/satellite.aar" jni/arm64-v8a/libgojni.so > "$libs/libgojni.so"
go version -m "$libs/libgojni.so" | awk '
	NR == 1 { print "go", $2 }
	$1 == "dep" && $2 !~ /^github\.com\/elpan-panel\// { print $2, $3 }' > "$libs/go-modules.txt"
rm "$libs/libgojni.so"
grep -q '^go go' "$libs/go-modules.txt" && grep -q '^golang.org/x/' "$libs/go-modules.txt" || {
	echo "the Go modules in the core cannot be read" >&2
	exit 1
}
mkdir -p "$libs/go"
cp "$(go env GOROOT)/LICENSE" "$(go env GOROOT)/PATENTS" "$libs/go/"

cd /src/android
# Its own project cache: an editor's Gradle on the host may hold android/.gradle.
gradle --no-daemon --console=plain -q --project-cache-dir /src/android/.cache/gradle-project "$GRADLE_TASK" \
	-PsatelliteVersion="$VERSION" -PsatelliteVersionCode="$VERSION_CODE"
mkdir -p out
case "$GRADLE_TASK" in
assembleRelease)
	apk=app/build/outputs/apk/release/app-release.apk
	if [ ! -f "$apk" ]; then
		echo "no signed release APK (is the key in android/signing/?)" >&2
		exit 1
	fi
	apksigner=$(ls -d "$ANDROID_HOME"/build-tools/*/apksigner | tail -1)
	"$apksigner" verify --print-certs "$apk"
	name="elpan-satellite-${VERSION}.apk"
	cp "$apk" "out/$name"
	sum=$(sha256sum "out/$name" | cut -d' ' -f1)
	echo "$sum  $name" > "out/$name.sha256"
	size=$(stat -c %s "out/$name")
	printf '{"versionCode": %s, "versionName": "%s", "file": "%s", "sha256": "%s", "size": %s}\n' \
		"$VERSION_CODE" "$VERSION" "$name" "$sum" "$size" > "out/elpan-satellite-${VERSION}.json"
	;;
*)
	cp app/build/outputs/apk/debug/app-debug.apk "out/elpan-satellite-${VERSION}-debug.apk"
	;;
esac
ls -l out/
