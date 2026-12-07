#!/usr/bin/env bash
# Build the docker-model CLI plugin for Windows, amd64 and arm64 (#584).
#
#   ./build.sh [output-dir]     default: ./out
#
# Output, per architecture: docker-model-<version>-windows-<arch>.exe, its
# .sha256, and a .commit.txt naming the source commit.
#
# Both architectures, unlike third_party/docker-cli, which builds only arm64:
# there, Docker publishes an amd64 docker.exe anyone can re-download and check,
# and replacing it with a trust-us build would be a loss. Here Docker
# publishes nothing for Windows on either architecture, so there is no
# verifiable-by-anyone binary to prefer. When upstream starts attaching
# Windows assets to docker/model-runner releases, the manifest points at them
# and this directory is deleted.
#
# Runs anywhere Docker runs; the compile happens in the pinned golang image.
# The plugin is pure Go (the Rust gateway is behind a build tag this does not
# set), so it cross-compiles from x86-64.
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
out="${1:-$here/out}"
# shellcheck source=versions.env
. "$here/versions.env"

mkdir -p "$out"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

echo "==> building docker/model-runner ${MODEL_TAG} (cmd/cli) for windows/amd64 and windows/arm64"

docker run --rm \
  -v "$work:/out" \
  -e "MODEL_TAG=$MODEL_TAG" \
  -e "MODEL_VERSION=$MODEL_VERSION" \
  -e "MODEL_SHA=${MODEL_SHA:-}" \
  -e "HOST_UID=$(id -u)" \
  -e "HOST_GID=$(id -g)" \
  "golang:${GO_VERSION}-alpine" sh -euc '
    apk add --no-cache git >/dev/null

    git -c advice.detachedHead=false clone --depth 1 --branch "$MODEL_TAG" \
      https://github.com/docker/model-runner.git /src >/dev/null 2>&1
    cd /src

    sha="$(git rev-parse HEAD)"
    if [ -n "$MODEL_SHA" ] && [ "$MODEL_SHA" != "$sha" ]; then
      echo "FATAL: docker/model-runner $MODEL_TAG resolved to $sha, expected $MODEL_SHA" >&2
      echo "  (a moved tag or a compromised source; refusing to build)" >&2
      exit 1
    fi
    [ -n "$MODEL_SHA" ] || echo "    WARNING: no expected SHA pinned; resolved $sha" >&2

    # The same flags as upstream'"'"'s `make release` for Windows, plus
    # CGO_ENABLED=0 stated rather than implied. Version is stamped so
    # `docker model version` reports something true. No timestamp, so two
    # builds of one commit are byte-identical and anyone can check these bytes
    # by building them again.
    cd cmd/cli
    for arch in amd64 arm64; do
      GOOS=windows GOARCH=$arch CGO_ENABLED=0 \
        go build -trimpath \
          -ldflags "-s -w -X github.com/docker/model-runner/cmd/cli/desktop.Version=${MODEL_TAG}" \
          -o "/out/docker-model-${MODEL_VERSION}-windows-${arch}.exe" .
      [ -s "/out/docker-model-${MODEL_VERSION}-windows-${arch}.exe" ] || { echo "no binary for $arch" >&2; exit 1; }
      printf "docker/model-runner %s %s\n" "$MODEL_TAG" "$sha" > "/out/docker-model-${MODEL_VERSION}-windows-${arch}.commit.txt"
    done
    chown -R "$HOST_UID:$HOST_GID" /out'

# The architecture is asserted, not assumed (#388): a cross-compile that
# produced the wrong machine type would pass everything else here.
# PE: "PE\0\0" at the offset in the 4 bytes at 0x3c, then a 2-byte
# little-endian machine type. 0x8664 is x86-64, 0xaa64 is ARM64.
for arch in amd64 arm64; do
    target="docker-model-${MODEL_VERSION}-windows-${arch}.exe"
    case "$arch" in amd64) want=6486 ;; arm64) want=64aa ;; esac
    pe_off=$(od -An -tu4 -j60 -N4 "$work/$target" | tr -d ' ')
    machine=$(od -An -tx1 -j"$((pe_off + 4))" -N2 "$work/$target" | tr -d ' ')
    echo "==> $target: PE machine type $machine"
    if [ "$machine" != "$want" ]; then
        echo "FATAL: $target has machine type $machine, expected $want" >&2
        exit 1
    fi
    cp "$work/$target" "$work/${target%.exe}.commit.txt" "$out/"
    (cd "$out" && sha256sum "$target" > "$target.sha256")
done

ls -la "$out"
echo "OK"
