FROM debian:bookworm-slim

RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates tzdata git ripgrep \
    && apt-get clean \
    && useradd --uid 10001 --no-create-home --shell /usr/sbin/nologin filepuff \
    && mkdir -p /workspace \
    && chown filepuff:filepuff /workspace

COPY mcp-filepuff /usr/local/bin/mcp-filepuff

USER filepuff
WORKDIR /workspace

ENTRYPOINT ["/usr/local/bin/mcp-filepuff"]
CMD ["-workspace", "/workspace"]
