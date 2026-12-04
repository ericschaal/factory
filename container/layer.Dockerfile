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
# The image's user agent, made unless it has one; mount points exist, owned
# by it, as in factory-base.
RUN if id agent >/dev/null 2>&1; then \
      [ "$(getent passwd agent | cut -d: -f6)" = /home/agent ] \
        || { echo "factory: the recipe's image has a user agent whose home is not /home/agent" >&2; exit 1; }; \
    else \
      useradd --create-home --home-dir /home/agent --shell /bin/bash agent; \
    fi \
 && echo 'agent ALL=(ALL) NOPASSWD:ALL' > /etc/sudoers.d/agent \
 && chmod 0440 /etc/sudoers.d/agent \
 && git config --system safe.directory '*' \
 && mkdir -p /work /home/agent/.gemini /home/agent/.claude \
 && chown agent:agent /work /home/agent /home/agent/.gemini /home/agent/.claude
COPY --from=base /factory/plugin /factory/plugin
COPY --from=base --chown=agent:agent /home/agent/.agents /home/agent/.agents
COPY --from=base --chown=agent:agent /home/agent/.local /home/agent/.local
USER agent
ENV PATH=/home/agent/.local/bin:$PATH DISABLE_AUTOUPDATER=1 AGY_CLI_DISABLE_AUTO_UPDATE=1
RUN command -v timeout git \
 && claude --version \
 && agy --version
WORKDIR /work
# Runs name their command whole: the image's own entrypoint would wrap it.
ENTRYPOINT []
