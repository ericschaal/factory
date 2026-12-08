# Layers the agent CLIs and the plugin from factory-base onto a repo's own
# image, a recipe's `image:`. The CLIs need glibc and the layer apt-get, so
# the image must be Debian or Ubuntu; any other fails here, saying so.
# Copying from a stage, not --from=${BASE}, keeps the legacy builder working.

ARG RECIPE_IMAGE
ARG BASE=factory-base
FROM ${BASE} AS base

FROM ${RECIPE_IMAGE}
USER root
ENV DEBIAN_FRONTEND=noninteractive LANG=C.UTF-8
RUN if ! command -v apt-get >/dev/null 2>&1; then \
      echo "factory: the recipe's image has no apt-get, so the agents cannot be added to it: use a Debian or Ubuntu image, or a recipe Dockerfile FROM factory-base" >&2; \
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
RUN command -v timeout git \
 && claude --version \
 && agy --version \
 && codex --version
WORKDIR /work
# Runs name their command whole: the image's own entrypoint would wrap it.
ENTRYPOINT []
