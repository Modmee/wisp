#!/usr/bin/env bash
# Build the desktop packages: client + official Node 22 LTS runtime + server, one archive per OS.
#   tools/package.sh            (env: OUT=<folder> default ./out, CACHE=<folder> default ./.cache, GO=<go binary>)
# Output: $OUT/<Name>-desktop-<ver>-{windows-x64.zip,macos-arm64.tar.gz,macos-x64.tar.gz,linux-x64.tar.gz} + SHA256SUMS
set -euo pipefail
export LC_ALL=C TZ=UTC
ROOT=$(cd "$(dirname "$0")/.." && pwd)
OUT=${OUT:-$ROOT/out}
CACHE=${CACHE:-$ROOT/.cache}
GO=${GO:-$(command -v go || echo /usr/local/go/bin/go)}
NAME=$(python3 -c 'import json,sys;print(json.load(open(sys.argv[1]))["name"])' "$ROOT/server/core/brand.json")
VER=$(python3 -c 'import json,sys;print(json.load(open(sys.argv[1]))["version"])' "$ROOT/server/core/brand.json")
SLUG=$(python3 -c 'import json,sys;print(json.load(open(sys.argv[1]))["slug"])' "$ROOT/server/core/brand.json")
mkdir -p "$OUT" "$CACHE/node"
STAGE=$(mktemp -d); trap 'rm -rf "$STAGE"' EXIT
# fixed timestamps so the archives are reproducible
STAMP=202601010000

# ---- 1. Node 22 LTS from nodejs.org, checked against SHASUMS256.txt
NODEVER=${NODEVER:-$(curl -sSf https://nodejs.org/dist/index.json | python3 -c 'import json,sys
d=json.load(sys.stdin)
print([x["version"] for x in d if x["version"].startswith("v22.") and x["lts"]][0])')}
echo "node $NODEVER"
SUMS="$CACHE/node/SHASUMS256-$NODEVER.txt"
[ -s "$SUMS" ] || curl -sSfo "$SUMS" "https://nodejs.org/dist/$NODEVER/SHASUMS256.txt"
fetch_node() { # $1 = archive file name
  local f="$CACHE/node/$1"
  [ -s "$f" ] || curl -sSfo "$f" "https://nodejs.org/dist/$NODEVER/$1"
  local want; want=$(awk -v n="$1" '$2==n{print $1}' "$SUMS")
  [ -n "$want" ] || { echo "no checksum for $1" >&2; exit 1; }
  local got; got=$(sha256sum "$f" | awk '{print $1}')
  [ "$want" = "$got" ] || { echo "CHECKSUM MISMATCH $1: $got != $want" >&2; rm -f "$f"; exit 1; }
  echo "  $1 sha256 ok ($got)" >&2
  echo "$f"
}

# ---- 2. the client, one build per target
CLIENT_OK=1
build_client() { # $1 GOOS $2 GOARCH $3 output
  local extra=""
  [ "$1" = windows ] && extra=" -H windowsgui"
  local cmd=(env CGO_ENABLED=0 GOFLAGS=-buildvcs=false GOPROXY=off GOOS="$1" GOARCH="$2" "$GO" build -trimpath -ldflags "-s -w -buildid=$extra" -o "$3" .)
  if (cd "$ROOT/client" && "${cmd[@]}") > "$STAGE/client-$1-$2.log" 2>&1; then
    echo "  client $1/$2 built" >&2
  else
    CLIENT_OK=0
    echo "  client $1/$2 FAILED to build:" >&2; sed 's/^/    /' "$STAGE/client-$1-$2.log" >&2
    { echo "cd client && CGO_ENABLED=0 GOFLAGS=-buildvcs=false GOPROXY=off GOOS=$1 GOARCH=$2 go build -trimpath -ldflags \"-s -w -buildid=$extra\" -o <out> ."
      sed 's/^/  # /' "$STAGE/client-$1-$2.log"; } >> "$STAGE/CLIENT-BUILD-PENDING.txt"
  fi
}

# ---- 3. one package
package() { # $1 label (windows-x64...) $2 node archive $3 GOOS $4 GOARCH
  local label=$1 archive=$2 goos=$3 goarch=$4
  local dir="$NAME-desktop-$VER-$label"
  local d="$STAGE/$dir"; mkdir -p "$d/runtime" "$d/server"
  local nf; nf=$(fetch_node "$archive")
  local x="$STAGE/x-$label"; mkdir -p "$x"
  if [[ $archive == *.zip ]]; then
    python3 -I -c 'import sys,zipfile; zipfile.ZipFile(sys.argv[1]).extractall(sys.argv[2])' "$nf" "$x"
    local top="$x/${archive%.zip}"
    cp "$top/node.exe" "$d/runtime/node.exe"
  else
    tar -xf "$nf" -C "$x"
    local top="$x/${archive%.tar.*}"
    cp "$top/bin/node" "$d/runtime/node"; chmod 755 "$d/runtime/node"
  fi
  cp "$top/LICENSE" "$d/runtime/LICENSE"
  # server: everything tracked under server/ except tests
  (cd "$ROOT/server" && cp -r launch.js package.json core "$d/server/")
  find "$d/server" -name '*.test.js' -delete
  # client
  local exe="$NAME"; [ "$goos" = windows ] && exe="$NAME.exe"
  build_client "$goos" "$goarch" "$d/$exe"
  local client_line="$exe"
  [ -f "$d/$exe" ] || client_line="$exe (NOT INCLUDED in this build: the desktop app did not compile)"
  # start scripts
  if [ "$goos" = windows ]; then
    printf '@echo off\r\nrem Start the %s server alone (normally the desktop app does this).\r\n"%%~dp0runtime\\node.exe" "%%~dp0server\\launch.js" %%*\r\npause\r\n' "$NAME" > "$d/start-server.cmd"
  else
    printf '#!/bin/sh\n# Start the %s server alone (normally the desktop app does this).\nD=$(cd "$(dirname "$0")" && pwd)\nexec "$D/runtime/node" "$D/server/launch.js" "$@"\n' "$NAME" > "$d/start-server.sh"
    chmod 755 "$d/start-server.sh"
  fi
  sed -e "s/@VERSION@/$VER/" -e "s/@CLIENT@/$client_line/" "$ROOT/tools/pkg/README.txt" > "$d/README.txt"
  cp "$ROOT/LICENSE" "$d/LICENSE"
  if [ "$goos" = windows ]; then sed -i 's/$/\r/' "$d/README.txt" "$d/LICENSE"; fi
  # normalise metadata: fixed time, no owner names
  find "$d" -exec touch -h -t $STAMP {} +
  find "$d" -type d -exec chmod 755 {} +
  find "$d" -type f ! -perm -u+x -exec chmod 644 {} +
  find "$d" -type f -perm -u+x -exec chmod 755 {} +
  local outf
  if [ "$goos" = windows ]; then
    outf="$OUT/$dir.zip"; rm -f "$outf"
    python3 -I "$ROOT/tools/pkg/mkzip.py" "$STAGE" "$dir" "$outf"
  else
    outf="$OUT/$dir.tar.gz"; rm -f "$outf"
    (cd "$STAGE" && find "$dir" | sort | tar --no-recursion --owner=0 --group=0 --numeric-owner --mtime=@1767225600 -cf - -T - | gzip -n -9 > "$outf")
  fi
  echo "built $outf" >&2
}

rm -f "$STAGE/CLIENT-BUILD-PENDING.txt"
package windows-x64 "node-$NODEVER-win-x64.zip"        windows amd64
package macos-arm64 "node-$NODEVER-darwin-arm64.tar.gz" darwin  arm64
package macos-x64   "node-$NODEVER-darwin-x64.tar.gz"   darwin  amd64
package linux-x64   "node-$NODEVER-linux-x64.tar.gz"    linux   amd64

if [ "$CLIENT_OK" = 1 ]; then rm -f "$OUT/CLIENT-BUILD-PENDING.txt"; else cp "$STAGE/CLIENT-BUILD-PENDING.txt" "$OUT/"; fi
(cd "$OUT" && sha256sum "$NAME"-desktop-"$VER"-*.zip "$NAME"-desktop-"$VER"-*.tar.gz > SHA256SUMS)
echo "node $NODEVER, client built for all targets: $([ $CLIENT_OK = 1 ] && echo yes || echo NO)"
cat "$OUT/SHA256SUMS"
