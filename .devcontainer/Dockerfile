# The image for agent runs in this repo: factory-base plus what AGENTS.md's
# checks need. Downloads pick their architecture from dpkg, as in
# container/Dockerfile.

# Must match the go directive in go.mod.
ARG GO_VERSION=1.27.4
FROM golang:${GO_VERSION} AS go

FROM factory-base
# Its major version must match node-version in .github/workflows/ci.yml.
ARG NODE_VERSION=26.15.0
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
USER root
# Node's arm64 build needs libatomic, which factory-base does not carry.
RUN apt-get update \
 && apt-get install -y --no-install-recommends libatomic1 \
 && rm -rf /var/lib/apt/lists/*
COPY --from=go /usr/local/go /usr/local/go
RUN arch="$(dpkg --print-architecture)" \
 && case "$arch" in \
      amd64) node=x64; bd_sha="$BD_SHA256_AMD64"; dolt_sha="$DOLT_SHA256_AMD64" ;; \
      arm64) node=arm64; bd_sha="$BD_SHA256_ARM64"; dolt_sha="$DOLT_SHA256_ARM64" ;; \
      *) echo "unsupported arch $arch" >&2; exit 1 ;; \
    esac \
 && cd /tmp \
 && tarball="node-v${NODE_VERSION}-linux-${node}.tar.xz" \
 && curl -fsSLO "https://nodejs.org/dist/v${NODE_VERSION}/${tarball}" \
 && curl -fsSL "https://nodejs.org/dist/v${NODE_VERSION}/SHASUMS256.txt" | grep " ${tarball}\$" | sha256sum -c - \
 && tar -xJf "$tarball" -C /usr/local --strip-components=1 --exclude='*.md' --exclude=LICENSE \
 && rm "$tarball" \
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
USER agent
# Turns off bd's anonymous usage metrics, as ci.yml does.
ENV PATH=/home/agent/go/bin:/usr/local/go/bin:$PATH BD_DISABLE_METRICS=1
RUN go version && npm --version && golangci-lint version && bd version && dolt version
