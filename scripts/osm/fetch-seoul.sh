#!/usr/bin/env bash
set -euo pipefail

root="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd)"
data="$root/data/osm"
country="$data/south-korea-latest.osm.pbf"
seoul="$data/seoul.osm.pbf"
url="https://download.geofabrik.de/asia/south-korea-latest.osm.pbf"

mkdir -p "$data"
if [[ -f "$seoul" ]]; then
    echo "서울 추출본이 이미 있습니다: $seoul"
    exit 0
fi

tmp="$(mktemp -d)"
output="$data/.seoul.$$.osm.pbf"
trap 'rm -rf -- "$tmp"; rm -f -- "$output"' EXIT

curl -fL "$url.md5" -o "$tmp/checksum"
if [[ ! -f "$country" ]]; then
    curl -fL "$url" -o "$tmp/country.osm.pbf"
    mv -- "$tmp/country.osm.pbf" "$country"
fi

read -r expected _ < "$tmp/checksum"
if [[ ! "$expected" =~ ^[[:xdigit:]]{32}$ ]]; then
    echo "체크섬 형식이 올바르지 않습니다." >&2
    exit 1
fi
actual="$(md5sum "$country")"
actual="${actual%% *}"
if [[ "${expected,,}" != "${actual,,}" ]]; then
    echo "대한민국 추출본의 체크섬이 일치하지 않습니다. 파일을 삭제한 후 다시 실행하세요: $country" >&2
    exit 1
fi

docker run --rm -v "$data:/data" debian:bookworm-slim \
    sh -lc 'apt-get update >/dev/null &&
            apt-get install -y --no-install-recommends osmium-tool >/dev/null &&
            osmium extract -b 126.76,37.41,127.19,37.72 /data/south-korea-latest.osm.pbf -o "$1"' \
    sh "/data/$(basename -- "$output")"
mv -- "$output" "$seoul"
echo "서울 추출본을 생성했습니다: $seoul"
