ARG RUNTIME_BASE=knowledge-rag/python:3.13-slim-trixie-168d3a5d10f2
FROM ${RUNTIME_BASE}
ARG REVISION
LABEL org.opencontainers.image.revision=${REVISION}
COPY --chmod=0555 knowledge-mcp /usr/local/bin/knowledge-mcp
RUN install -d -o 65532 -g 65532 /var/lib/knowledge-mcp
WORKDIR /var/lib/knowledge-mcp
USER 65532:65532
EXPOSE 8086
ENTRYPOINT ["/usr/local/bin/knowledge-mcp"]
CMD ["serve"]
