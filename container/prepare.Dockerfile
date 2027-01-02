ARG BASE
FROM ${BASE}
ENV PATH=/home/agent/.local/bin:$PATH
ARG SCRIPT
# Keep the checkout out of image layers, including deleted files.
RUN --mount=type=bind,target=/tmp/factory-prepare \
    bash /tmp/factory-prepare/prepare.sh "$SCRIPT" </tmp/factory-prepare/project.tar
ARG KEY
LABEL factory.prepare=${KEY}
ENTRYPOINT ["/bin/bash", "-ec", "if [ -f \"$HOME/.local/factory-env\" ]; then . \"$HOME/.local/factory-env\"; fi; exec \"$@\"", "bash"]
