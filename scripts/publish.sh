#!/usr/bin/env bash

# This file is part of Elpan software.
#
# (c) PT Elpan Solusi Digital <https://elpan.io>
#
# For the full copyright and license information, please view the LICENSE file
# that was distributed with this source code.

# Publishes the satellite's downloads to a static web directory (Apache)
# over rsync:
#
#   <target>/index.html   copy-and-paste instructions for each way to run a
#                         satellite (a container, a Raspberry Pi, an Android
#                         phone), and the newest file of each kind with its
#                         size, version and sha256
#   <target>/guide.html   docs/deploy.md; rpi.html and android.html, the
#                         READMEs it links to
#   <target>/rpi/         the Raspberry Pi images (rpi/out/): .img.xz,
#                         -files.zip and their .sha256 (a directory listing)
#   <target>/android/     the release APK (android/out/) and its .sha256, and
#                         latest.json, which the operator names in the
#                         central server's config (SATELLITE_ANDROID_LATEST)
#                         for the app's update check (a directory listing)
#
# Older versions' files stay (nothing is deleted); the index lists the
# newest. An APK whose versionCode is not above the published one is refused
# (phones would not take it as an update). Nothing here names a deployment:
# the target and its public URL are arguments.
#
# usage: scripts/publish.sh <user@host:path | local dir> <public URL>
#        (or the public URL in PUBLISH_URL)
set -euo pipefail

usage="usage: scripts/publish.sh <user@host:path | local dir> <public URL, e.g. https://downloads.example.net/satellite>"
target=${1:?$usage}
target=${target%/}
base_url=${2:-${PUBLISH_URL:-}}
[ -n "$base_url" ] || { echo "$usage" >&2; exit 2; }
base_url=${base_url%/}
case "$base_url" in https://*) ;; *) echo "publish: the public URL must be https://…" >&2; exit 2 ;; esac
host=${target%%:*}
dir=${target#*:}
cd "$(dirname "$0")/.."

die() { echo "publish: $*" >&2; exit 1; }

# ---- what to publish ----

rpi_files=()
for arch in armhf aarch64; do
	v=$(ls -t rpi/out/elpan-satellite-rpi-"$arch"-*.version 2>/dev/null | head -1 || true)
	[ -n "$v" ] || die "no Raspberry Pi image for $arch in rpi/out (make -C rpi images)"
	b=${v%.version}
	for f in "$b.img.xz" "$b-files.zip"; do
		[ -f "$f" ] && [ -f "$f.sha256" ] || die "missing $f or its .sha256"
		(cd rpi/out && sha256sum --quiet -c "$(basename "$f").sha256") || die "$f does not match its .sha256"
		rpi_files+=("$f" "$f.sha256")
	done
done

meta=$(python3 -I - android/out <<'EOF'
import glob, json, os, sys
best = None
for p in glob.glob(os.path.join(sys.argv[1], "elpan-satellite-*.json")):
    with open(p) as f:
        m = json.load(f)
    if best is None or m["versionCode"] > best[1]["versionCode"]:
        best = (p, m)
print(best[0] if best else "")
EOF
)
[ -n "$meta" ] || die "no release APK in android/out (make -C android release)"
apk=android/out/$(python3 -I -c 'import json,sys; print(json.load(open(sys.argv[1]))["file"])' "$meta")
[ -f "$apk" ] && [ -f "$apk.sha256" ] || die "missing $apk or its .sha256"
(cd android/out && sha256sum --quiet -c "$(basename "$apk").sha256") || die "$apk does not match its .sha256"
code=$(python3 -I -c 'import json,sys; print(json.load(open(sys.argv[1]))["versionCode"])' "$meta")
sum=$(cut -d' ' -f1 "$apk.sha256")

# ---- versionCode must grow ----

published=$(curl -fsS "$base_url/android/latest.json" 2>/dev/null || true)
if [ -n "$published" ]; then
	read -r pcode psum < <(python3 -I -c 'import json,sys; j=json.loads(sys.argv[1]); print(j["versionCode"], j.get("sha256",""))' "$published")
	if [ "$code" -lt "$pcode" ] || { [ "$code" -eq "$pcode" ] && [ "$sum" != "$psum" ]; }; then
		die "$apk has versionCode $code; $pcode is published (it must be higher)"
	fi
fi

# ---- the pages ----

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
pages=(docs/deploy.md=guide.html rpi/README.md=rpi.html android/README.md=android.html)
python3 -I scripts/md2html.py docs/deploy.md "$tmp/guide.html" "Deploying an Elpan satellite" "${pages[@]}"
python3 -I scripts/md2html.py rpi/README.md "$tmp/rpi.html" "The Elpan satellite on a Raspberry Pi" "${pages[@]}"
python3 -I scripts/md2html.py android/README.md "$tmp/android.html" "The Elpan satellite on an Android phone" "${pages[@]}"

python3 -I - "$base_url" "$meta" "$tmp" "${rpi_files[@]}" <<'PAGE'
import html, json, os, sys, time

base, meta_path, out = sys.argv[1], sys.argv[2], sys.argv[3]
rpi = [f for f in sys.argv[4:] if not f.endswith(".sha256")]
with open(meta_path) as f:
    meta = json.load(f)
apk = os.path.join(os.path.dirname(meta_path), meta["file"])

latest = {"versionCode": meta["versionCode"], "versionName": meta["versionName"],
          "url": f"{base}/android/{meta['file']}", "sha256": meta["sha256"]}
with open(os.path.join(out, "latest.json"), "w") as f:
    json.dump(latest, f, indent=2)
    f.write("\n")

def sha(p):
    with open(p + ".sha256") as f:
        return f.read().split()[0]

def size(n):
    return f"{n / 1e6:.1f} MB"

def link(sub, p):
    n = html.escape(os.path.basename(p))
    return f'<a href="{sub}/{n}">{n}</a>'

rows = []
def row(kind, path, sub, ver):
    n = html.escape(os.path.basename(path))
    rows.append(f'<tr><td>{html.escape(kind)}</td><td>{link(sub, path)} (<a href="{sub}/{n}.sha256">sha256</a>)</td>'
                f'<td>{html.escape(ver)}</td><td>{size(os.path.getsize(path))}</td><td><code>{sha(path)}</code></td></tr>')

row("Android phone", apk, "android", meta["versionName"])
imgs = {}
for p in rpi:
    n = os.path.basename(p)
    arch = "aarch64" if "-aarch64-" in n else "armhf"
    what = {"aarch64": "Raspberry Pi 3, 4, 5, Zero 2 W (64-bit)",
            "armhf": "Raspberry Pi 1, 2, 3, Zero, Zero W (32-bit)"}[arch]
    if n.endswith("-files.zip"):
        what += ", as files for a FAT32 card"
    else:
        imgs[arch] = p
    ver = n.split(f"-rpi-{arch}-")[1].removesuffix(".img.xz").removesuffix("-files.zip")
    row(what, p, "rpi", ver)

E = "https://obs.example.net"
img = os.path.basename(imgs.get("armhf", ""))
page = f"""<!doctype html>
<html lang="en"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Elpan satellite downloads</title>
<style>
:root {{ color-scheme: light dark; }}
body {{ font-family: system-ui, sans-serif; line-height: 1.5; max-width: 50em; margin: 0 auto;
  padding: 1em 16px 3em; overflow-wrap: break-word; }}
pre {{ background: rgba(127,127,127,.12); padding: .7em .9em; overflow-x: auto; border-radius: 6px;
  font-size: .85em; line-height: 1.35; }}
code {{ font-size: .9em; }}
.table {{ overflow-x: auto; }}
table {{ border-collapse: collapse; }}
td, th {{ border: 1px solid rgba(127,127,127,.4); padding: .3em .5em; text-align: left; vertical-align: top; }}
td code {{ font-size: .75em; word-break: break-all; }}
a {{ color: #1565c0; }}
@media (prefers-color-scheme: dark) {{ a {{ color: #90caf9; }} }}
</style></head>
<body>
<h1>Elpan reachability satellite</h1>
<p>A satellite checks your operator's servers from the network it sits on (your home line, your
office, your phone's carrier) and reports what it sees to their central server. Everywhere below,
replace <code>{E}</code> with the address your operator gives you. After it starts, the
satellite shows a <b>pairing code</b>: send it to your operator, who approves it.
The full guide: <a href="guide.html">deploying a satellite</a>.</p>

<h2>On a Linux machine with a container runtime</h2>
<p>Any always-on Linux box (a home server, a NAS, a small VPS), Podman 4.4+ or Docker. As root:</p>
<p><b>Podman with systemd</b> (starts at boot, updates itself):</p>
<pre>export ELPAN_SATELLITE_ENDPOINT={E}
mkdir -p /etc/containers/systemd
cat &gt; /etc/containers/systemd/elpan-satellite.container &lt;&lt;EOF
[Unit]
Description=Elpan reachability satellite
Wants=network-online.target
After=network-online.target

[Container]
Image=ghcr.io/elpan-panel/elpan-satellite:latest
ContainerName=elpan-satellite
AutoUpdate=registry
Network=host
Volume=elpan-satellite:/var/lib/elpan-satellite
Environment=ELPAN_SATELLITE_ENDPOINT=$ELPAN_SATELLITE_ENDPOINT

[Service]
Restart=always

[Install]
WantedBy=multi-user.target
EOF
systemctl daemon-reload
systemctl start elpan-satellite
systemctl enable --now podman-auto-update.timer
podman exec elpan-satellite elpan-satellite id      # the pairing code</pre>
<p><b>Docker</b>:</p>
<pre>docker run -d --name elpan-satellite --restart always --network host \\
  -v elpan-satellite:/var/lib/elpan-satellite \\
  -e ELPAN_SATELLITE_ENDPOINT={E} \\
  ghcr.io/elpan-panel/elpan-satellite:latest
docker exec elpan-satellite elpan-satellite id      # the pairing code</pre>
<p><b>Docker Compose</b> (<code>compose.yaml</code>, then <code>docker compose up -d</code>):</p>
<pre>services:
  elpan-satellite:
    image: ghcr.io/elpan-panel/elpan-satellite:latest
    restart: always
    network_mode: host
    environment:
      ELPAN_SATELLITE_ENDPOINT: {E}
    volumes:
      - elpan-satellite:/var/lib/elpan-satellite
volumes:
  elpan-satellite:</pre>
<p>It needs host networking (it measures this machine's network) and the volume (its identity).
More, including a NAS and running without containers: <a href="guide.html#1-start-it">the guide</a>.</p>

<h2>On a Raspberry Pi</h2>
<ol>
<li>Download the image for your Pi from the table below.</li>
<li>Write it to a microSD card: <a href="https://www.raspberrypi.com/software/">Raspberry Pi Imager</a>,
<i>Choose OS</i>, <i>Use custom</i>, the <code>.img.xz</code> (skip its "OS customisation"); or
<pre>xz -dc {html.escape(img or "elpan-satellite-rpi-…img.xz")} | sudo dd of=/dev/sdX bs=4M conv=fsync status=progress</pre></li>
<li>On the card (it shows up as a drive), create <code>satellite.conf</code> next to
<code>satellite.conf.example</code>, with one line:
<pre>ELPAN_SATELLITE_ENDPOINT={E}</pre></li>
<li>Put the card in the Pi, plug it into the router with a cable, power it. The green light blinks
slowly while it waits for approval; <code>elpan/identity.txt</code> on the card has its device id
and pairing code.</li>
</ol>
<p>Wi-Fi, SSH and the light's codes: <a href="rpi.html">the Raspberry Pi guide</a>.</p>

<h2>On an Android phone</h2>
<ol>
<li>On the phone, open this page and tap the APK in the table below.</li>
<li>Allow your browser to install apps when Android asks (once), then <i>Install</i>.</li>
<li>Open <b>Elpan Satellite</b>, read what it sends, tap <i>OK</i>.</li>
<li>Enter <code>{E}</code> (your operator's address), or scan the QR code your operator
shows you, and tap <i>Register</i>. The screen shows the pairing code.</li>
</ol>
<p>It measures in the background every 15 minutes, using a little mobile data on purpose:
<a href="android.html">the Android guide</a>.</p>

<h2>Downloads</h2>
<div class="table"><table><tr><th>For</th><th>File</th><th>Version</th><th>Size</th><th>SHA-256</th></tr>
{chr(10).join(rows)}
</table></div>
<p>All versions: <a href="android/">android/</a>, <a href="rpi/">rpi/</a>.
Container images: <code>ghcr.io/elpan-panel/elpan-satellite</code>.
Updated {time.strftime("%Y-%m-%d %H:%M UTC", time.gmtime())}.</p>
</body></html>
"""
with open(os.path.join(out, "index.html"), "w") as f:
    f.write(page)
PAGE

# The server's types: an APK as an APK (or phones' browsers will not offer
# to install it), the checksums as text; listings of every version in
# android/ and rpi/ (Apache, .htaccess).
cat >"$tmp/htaccess-top" <<'HT'
AddType application/vnd.android.package-archive .apk
AddType text/plain .sha256
AddType application/json .json
AddCharset utf-8 .html .json .sha256
DirectoryIndex index.html
HT
cat >"$tmp/htaccess-dir" <<'HT'
Options +Indexes
IndexOptions FancyIndexing NameWidth=* SuppressDescription VersionSort Charset=UTF-8
IndexOrderDefault Descending Date
IndexIgnore .htaccess
HT

# ---- upload: the files first, latest.json and the pages last ----

if [[ $target == *:* ]]; then
	ssh "$host" "mkdir -p '$dir/rpi' '$dir/android' && chmod 755 '$dir' '$dir/rpi' '$dir/android'"
else # a local directory, to look at the result first
	mkdir -p "$target/rpi" "$target/android"
fi
rsync -t --chmod=F644 "${rpi_files[@]}" "$target/rpi/"
rsync -t --chmod=F644 "$apk" "$apk.sha256" "$target/android/"
rsync -t --chmod=F644 "$tmp/htaccess-dir" "$target/rpi/.htaccess"
rsync -t --chmod=F644 "$tmp/htaccess-dir" "$target/android/.htaccess"
rsync -t --chmod=F644 "$tmp/latest.json" "$target/android/latest.json"
rsync -t --chmod=F644 "$tmp/htaccess-top" "$target/.htaccess"
rsync -t --chmod=F644 "$tmp/guide.html" "$tmp/rpi.html" "$tmp/android.html" "$tmp/index.html" "$target/"

echo "published to $target ($base_url/): $(basename "$apk") (versionCode $code), $(basename "${rpi_files[0]}" .sha256) and the others"
