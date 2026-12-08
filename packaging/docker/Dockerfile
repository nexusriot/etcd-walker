# Hermetic release builder for etcd-walker — what `make all` runs in.
#
# Everything the release needs is fixed here, not taken from the host:
#   * the Go toolchain: the golang image matching go.mod's `toolchain` line,
#     pinned by digest (bump both together);
#   * the packaging tools — dpkg-deb, rpmbuild, makensis, python3 — from a
#     dated snapshot of the Debian archive, so a rebuild months later
#     installs the very same package versions;
#   * every Go module, downloaded at image build time from go.mod/go.sum
#     (checksum-verified). The build itself then runs with --network none
#     and GOPROXY=off: it cannot fetch anything.
#
# The Makefile builds this with only go.mod, go.sum and this file as the
# context; nothing else of the tree is baked in. See DESIGN §10.

ARG GO_IMAGE=golang:1.24.6-bookworm@sha256:ab1d1823abb55a9504d2e3e003b75b36dbeb1cbcc4c92593d85a84ee46becc6c
FROM ${GO_IMAGE}

ARG DEBIAN_SNAPSHOT=20261201T000000Z
RUN set -eu; \
    rm -f /etc/apt/sources.list.d/*; \
    printf '%s\n' \
      "deb [check-valid-until=no] http://snapshot.debian.org/archive/debian/${DEBIAN_SNAPSHOT} bookworm main" \
      "deb [check-valid-until=no] http://snapshot.debian.org/archive/debian/${DEBIAN_SNAPSHOT} bookworm-updates main" \
      "deb [check-valid-until=no] http://snapshot.debian.org/archive/debian-security/${DEBIAN_SNAPSHOT} bookworm-security main" \
      > /etc/apt/sources.list; \
    apt-get -o Acquire::Retries=5 update; \
    apt-get install -y --no-install-recommends rpm nsis python3 xz-utils; \
    rm -rf /var/lib/apt/lists/*

ENV GOTOOLCHAIN=local \
    GOFLAGS=-mod=readonly \
    CGO_ENABLED=0

COPY go.mod go.sum /tmp/mod/
RUN set -eu; \
    cd /tmp/mod; \
    GOPROXY=https://proxy.golang.org,direct go mod download all; \
    chmod -R a+rX "$(go env GOMODCACHE)"; \
    rm -rf /tmp/mod

# From here on nothing may come from the network.
ENV GOPROXY=off \
    EW_IN_BUILDER=1

WORKDIR /src
