# The factory's images for agent runs. The build context holds this file and
# the factory plugin at plugin/.
#
#   base     the agent CLIs and the plugin, which container/layer.Dockerfile
#            adds to a repo's own recipe
#   default  base plus common toolchains, for repos without a recipe
#
# It uses nothing BuildKit alone has (TARGETARCH included): downloads pick
# their architecture from dpkg, so the legacy builder and amd64 hosts work.

ARG GO_VERSION=1.27.4
ARG UV_VERSION=0.13.12
FROM golang:${GO_VERSION} AS go
FROM ghcr.io/astral-sh/uv:${UV_VERSION} AS uv

FROM ubuntu:24.04 AS base
# The agy installer takes no version: a build gets its latest release.
ARG CLAUDE_VERSION=2.1.336
ARG CODEX_VERSION=0.174.0
ENV DEBIAN_FRONTEND=noninteractive LANG=C.UTF-8
RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates curl git jq sudo netcat-openbsd xz-utils \
 && rm -rf /var/lib/apt/lists/*
# uid 1000 belongs to the image's ubuntu user; agent takes it. A named volume
# mounted where the image has no folder comes up owned by root, so every
# mount point exists here, owned by agent. Mirrors belong to another uid.
RUN userdel --remove ubuntu \
 && useradd --create-home --uid 1000 --shell /bin/bash agent \
 && echo 'agent ALL=(ALL) NOPASSWD:ALL' > /etc/sudoers.d/agent \
 && chmod 0440 /etc/sudoers.d/agent \
 && git config --system safe.directory '*' \
 && mkdir -p /work /home/agent/.gemini /home/agent/.claude /home/agent/.codex \
 && chown agent:agent /work /home/agent/.gemini /home/agent/.claude /home/agent/.codex
COPY plugin /factory/plugin
# agy loads skills from ~/.agents/skills; they read ../../shared.
COPY --chown=agent:agent plugin/skills /home/agent/.agents/skills
COPY --chown=agent:agent plugin/shared /home/agent/.agents/shared
USER agent
ENV PATH=/home/agent/.local/bin:$PATH DISABLE_AUTOUPDATER=1 AGY_CLI_DISABLE_AUTO_UPDATE=1
RUN curl -fsSL https://claude.ai/install.sh | bash -s -- "$CLAUDE_VERSION" \
 && rm -rf /home/agent/.claude/downloads \
 && claude --version
RUN curl -fsSL https://antigravity.google/cli/install.sh | bash \
 && agy --version
# Codex's release package, under ~/.local with the other CLIs, which is what
# layer.Dockerfile copies.
RUN arch="$(dpkg --print-architecture)" \
 && case "$arch" in amd64) codex=x86_64 ;; arm64) codex=aarch64 ;; *) echo "unsupported arch $arch" >&2; exit 1 ;; esac \
 && tarball="codex-package-${codex}-unknown-linux-musl.tar.gz" \
 && release="https://github.com/openai/codex/releases/download/rust-v${CODEX_VERSION}" \
 && cd /tmp \
 && curl -fsSLO "${release}/${tarball}" \
 && curl -fsSL "${release}/codex-package_SHA256SUMS" | grep " ${tarball}\$" | sha256sum -c - \
 && mkdir -p /home/agent/.local/lib/codex /home/agent/.local/bin \
 && tar -xzf "$tarball" -C /home/agent/.local/lib/codex \
 && rm "$tarball" \
 && ln -s ../lib/codex/bin/codex /home/agent/.local/bin/codex \
 && codex --version
WORKDIR /work

FROM base AS default
ARG NODE_VERSION=24.23.0
ARG RUST_VERSION=1.100.1
ARG BAZELISK_VERSION=1.31.0
USER root
RUN apt-get update \
 && apt-get install -y --no-install-recommends build-essential pkg-config clang libclang-dev python3 python3-venv unzip \
 && rm -rf /var/lib/apt/lists/*
COPY --from=go /usr/local/go /usr/local/go
COPY --from=uv /uv /uvx /usr/local/bin/
RUN arch="$(dpkg --print-architecture)" \
 && case "$arch" in amd64) node=x64 ;; arm64) node=arm64 ;; *) echo "unsupported arch $arch" >&2; exit 1 ;; esac \
 && tarball="node-v${NODE_VERSION}-linux-${node}.tar.xz" \
 && cd /tmp \
 && curl -fsSLO "https://nodejs.org/dist/v${NODE_VERSION}/${tarball}" \
 && curl -fsSL "https://nodejs.org/dist/v${NODE_VERSION}/SHASUMS256.txt" | grep " ${tarball}\$" | sha256sum -c - \
 && tar -xJf "$tarball" -C /usr/local --strip-components=1 --exclude='*.md' --exclude=LICENSE \
 && rm "$tarball" \
 && curl -fsSL -o /usr/local/bin/bazel "https://github.com/bazelbuild/bazelisk/releases/download/v${BAZELISK_VERSION}/bazelisk-linux-${arch}" \
 && chmod 0755 /usr/local/bin/bazel
USER agent
ENV PATH=/home/agent/.cargo/bin:/home/agent/go/bin:/usr/local/go/bin:$PATH
RUN curl -fsSL https://sh.rustup.rs | sh -s -- -y --no-modify-path --profile minimal --default-toolchain "$RUST_VERSION" \
 && go version && node --version && npm --version && cargo --version && uv --version && python3 --version && clang --version
