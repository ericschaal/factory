# The image for agent runs in this repo: what AGENTS.md's checks need, on
# the official Go image. The factory adds the agents on top
# (docs/containers.md). Node comes from the official node image of the same
# Debian release, so the libraries it needs are the Go image's own.
# Downloads pick their architecture from dpkg, as in container/Dockerfile.

# Must match the go directive in go.mod.
ARG GO_VERSION=1.27.5
# Its major version must match node-version in .github/workflows/ci.yml.
ARG NODE_VERSION=26.15.0
ARG DEBIAN=trixie
FROM node:${NODE_VERSION}-${DEBIAN}-slim AS node

FROM golang:${GO_VERSION}-${DEBIAN}
# Must match the golangci-lint version in .github/workflows/ci.yml.
ARG GOLANGCI_LINT_VERSION=2.15.0
# Must match BD_VERSION and BD_SHA256 in .github/workflows/ci.yml; ci.yml
# has the amd64 sum only.
ARG BD_VERSION=1.3.4
ARG BD_SHA256_AMD64=175c26904bde3ff9168d2282ff6b56f17b17f60c22fa5acb3dacc9fb3465303a
ARG BD_SHA256_ARM64=f4ee6eb3ec79bb2d7eb9d717c73efbcb6fa763cc70f726b4d055b72afdd68ad5
# Must match DOLT_VERSION and DOLT_SHA256 in .github/workflows/ci.yml; ci.yml
# has the amd64 sum only.
ARG DOLT_VERSION=2.7.8
ARG DOLT_SHA256_AMD64=65d157750ba0d44e88baa16c675d34cdc8489cba2e17d656fb1a671d8213469d
ARG DOLT_SHA256_ARM64=2de7d0ef85fd2acb7aeb53dd7846d6d8cd13ae105d872bbb044f7ea74d70f747
COPY --from=node /usr/local/bin/node /usr/local/bin/node
COPY --from=node /usr/local/lib/node_modules /usr/local/lib/node_modules
RUN ln -s ../lib/node_modules/npm/bin/npm-cli.js /usr/local/bin/npm \
 && ln -s ../lib/node_modules/npm/bin/npx-cli.js /usr/local/bin/npx \
 && arch="$(dpkg --print-architecture)" \
 && case "$arch" in \
      amd64) bd_sha="$BD_SHA256_AMD64"; dolt_sha="$DOLT_SHA256_AMD64" ;; \
      arm64) bd_sha="$BD_SHA256_ARM64"; dolt_sha="$DOLT_SHA256_ARM64" ;; \
      *) echo "unsupported arch $arch" >&2; exit 1 ;; \
    esac \
 && cd /tmp \
 && lint="golangci-lint-${GOLANGCI_LINT_VERSION}-linux-${arch}" \
 && release="https://github.com/golangci/golangci-lint/releases/download/v${GOLANGCI_LINT_VERSION}" \
 && curl -fsSLO "${release}/${lint}.tar.gz" \
 && curl -fsSL "${release}/golangci-lint-${GOLANGCI_LINT_VERSION}-checksums.txt" | grep " ${lint}.tar.gz\$" | sha256sum -c - \
 && tar -xzf "${lint}.tar.gz" --strip-components=1 -C /usr/local/bin "${lint}/golangci-lint" \
 && rm "${lint}.tar.gz" \
 && curl -fsSLo bd.tar.gz "https://github.com/gastownhall/beads/releases/download/v${BD_VERSION}/beads_${BD_VERSION}_linux_${arch}.tar.gz" \
 && echo "${bd_sha}  bd.tar.gz" | sha256sum -c - \
 && tar -xzf bd.tar.gz -C /usr/local/bin bd \
 && rm bd.tar.gz \
 && curl -fsSLo dolt.tar.gz "https://github.com/dolthub/dolt/releases/download/v${DOLT_VERSION}/dolt-linux-${arch}.tar.gz" \
 && echo "${dolt_sha}  dolt.tar.gz" | sha256sum -c - \
 && tar -xzf dolt.tar.gz --strip-components=2 -C /usr/local/bin "dolt-linux-${arch}/bin/dolt" \
 && rm dolt.tar.gz
# Turns off bd's anonymous usage metrics, as ci.yml does.
ENV BD_DISABLE_METRICS=1
# Runs are uid 1000, which this image has no user for yet: the tools must
# start as it.
USER 1000
RUN export HOME=/tmp \
 && go version && node --version && npm --version && golangci-lint version && bd version && dolt version
USER root
