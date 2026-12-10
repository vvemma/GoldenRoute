$ErrorActionPreference = 'Stop'

$root = (Resolve-Path (Join-Path $PSScriptRoot '../..')).Path
$data = Join-Path $root 'data/osm'
$country = Join-Path $data 'south-korea-latest.osm.pbf'
$seoul = Join-Path $data 'seoul.osm.pbf'
$url = 'https://download.geofabrik.de/asia/south-korea-latest.osm.pbf'

New-Item -ItemType Directory -Force -Path $data | Out-Null
if (Test-Path -LiteralPath $seoul -PathType Leaf) {
    Write-Host "서울 추출본이 이미 있습니다: $seoul"
    exit 0
}

$id = [guid]::NewGuid().ToString('N')
$tmp = Join-Path ([System.IO.Path]::GetTempPath()) "goldenroute-osm-$id"
$outputName = ".seoul.$id.osm.pbf"
$output = Join-Path $data $outputName
New-Item -ItemType Directory -Path $tmp | Out-Null
try {
    $checksum = Join-Path $tmp 'checksum'
    Invoke-WebRequest -UseBasicParsing -Uri "$url.md5" -OutFile $checksum
    if (-not (Test-Path -LiteralPath $country -PathType Leaf)) {
        $download = Join-Path $tmp 'country.osm.pbf'
        Invoke-WebRequest -UseBasicParsing -Uri $url -OutFile $download
        Move-Item -LiteralPath $download -Destination $country
    }

    $checksumText = (Get-Content -LiteralPath $checksum -Raw).Trim()
    if ($checksumText -notmatch '^([0-9a-fA-F]{32})\s') {
        throw '체크섬 형식이 올바르지 않습니다.'
    }
    $expected = $Matches[1]
    $actual = (Get-FileHash -LiteralPath $country -Algorithm MD5).Hash
    if ($expected -ne $actual) {
        throw "대한민국 추출본의 체크섬이 일치하지 않습니다. 파일을 삭제한 후 다시 실행하세요: $country"
    }

    # Windows PowerShell 5.1 은 네이티브 명령의 stderr(이미지 내려받기 안내, apt 경고 등)를
    # 오류로 바꿔 'Stop' 에서 스크립트를 끊는다. 이 호출 동안만 'Continue' 로 두고 종료 코드로 판단한다.
    $prevPreference = $ErrorActionPreference
    $ErrorActionPreference = 'Continue'
    & docker run --rm -v "${data}:/data" debian:bookworm-slim sh -lc "
        apt-get update >/dev/null &&
        apt-get install -y --no-install-recommends osmium-tool >/dev/null &&
        osmium extract -b '126.76,37.41,127.19,37.72' /data/south-korea-latest.osm.pbf -o '/data/$outputName'
    " 2>&1 | ForEach-Object { Write-Host "$_" }
    $exitCode = $LASTEXITCODE
    $ErrorActionPreference = $prevPreference
    if ($exitCode -ne 0) {
        throw "osmium 추출 실패 (종료 코드 $exitCode)"
    }
    Move-Item -LiteralPath $output -Destination $seoul
    Write-Host "서울 추출본을 생성했습니다: $seoul"
}
finally {
    Remove-Item -LiteralPath $tmp -Recurse -Force
    Remove-Item -LiteralPath $output -Force -ErrorAction SilentlyContinue
}
