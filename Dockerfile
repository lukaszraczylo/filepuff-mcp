FROM alpine:3.21

RUN apk add --no-cache ca-certificates tzdata git ripgrep \
    && adduser -D -u 10001 filepuff \
    && mkdir -p /workspace \
    && chown filepuff:filepuff /workspace

COPY mcp-filepuff /usr/local/bin/mcp-filepuff

USER filepuff
WORKDIR /workspace

ENTRYPOINT ["/usr/local/bin/mcp-filepuff"]
CMD ["-workspace", "/workspace"]
