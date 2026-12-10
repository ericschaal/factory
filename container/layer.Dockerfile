# Layers the agent CLIs and the plugin from factory-base onto a repo's own
# image: a recipe's `image:`, or the image its Dockerfile builds. The CLIs
# need glibc and the layer apt-get, so the image must be Debian or Ubuntu;
# any other fails here, saying so.
# Copying from a stage, not --from=${BASE}, keeps the legacy builder working.

ARG RECIPE_IMAGE
ARG BASE=factory-base
FROM ${BASE} AS base

FROM ${RECIPE_IMAGE}
USER root
ENV DEBIAN_FRONTEND=noninteractive LANG=C.UTF-8
RUN if ! command -v apt-get >/dev/null 2>&1; then \
      echo "factory: the recipe's image has no apt-get, so the agents cannot be added to it. It must be Debian or Ubuntu: for an Alpine image, use the Debian variant of the same image, such as node:26-bookworm-slim instead of node:26-alpine" >&2; \
      exit 1; \
    fi \
 && apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates curl git jq sudo \
 && rm -rf /var/lib/apt/lists/*
# User agent has uid 1000 and home /home/agent, as in factory-base: a user
# of the image's that holds uid 1000 goes, as factory-base's ubuntu does,
# and an agent of the image's is made again so. Mount points exist, owned by
# agent, as in factory-base.
RUN other="$(getent passwd 1000 | cut -d: -f1)" \
 && if [ -n "$other" ] && [ "$other" != agent ]; then userdel "$other"; fi \
 && if id agent >/dev/null 2>&1; then userdel agent; fi \
 && group= \
 && if getent group agent >/dev/null; then group="--gid agent"; fi \
 && useradd --uid 1000 $group --create-home --home-dir /home/agent --shell /bin/bash agent \
 && chown -R agent:agent /home/agent \
 && echo 'agent ALL=(ALL) NOPASSWD:ALL' > /etc/sudoers.d/agent \
 && chmod 0440 /etc/sudoers.d/agent \
 && git config --system safe.directory '*' \
 && mkdir -p /work /home/agent/.gemini /home/agent/.claude /home/agent/.codex \
 && chown agent:agent /work /home/agent/.gemini /home/agent/.claude /home/agent/.codex
COPY --from=base /factory/plugin /factory/plugin
COPY --from=base --chown=agent:agent /home/agent/.agents /home/agent/.agents
COPY --from=base --chown=agent:agent /home/agent/.local /home/agent/.local
USER agent
ENV HOME=/home/agent PATH=/home/agent/.local/bin:$PATH DISABLE_AUTOUPDATER=1 AGY_CLI_DISABLE_AUTO_UPDATE=1
# What every run starts, started as user agent: an image where uid 1000
# cannot run them fails here rather than mid-run.
RUN for c in "timeout 10 true" "git --version" "claude --version" "agy --version" "codex --version"; do \
      if ! out="$($c 2>&1)"; then \
        echo "$out" >&2; \
        echo "factory: '$c' fails as user agent (uid 1000, HOME=/home/agent): install the recipe's tools system-wide or as uid 1000, not for root alone" >&2; \
        exit 1; \
      fi; \
    done
WORKDIR /work
# Runs name their command whole: the image's own entrypoint would wrap it.
ENTRYPOINT []
