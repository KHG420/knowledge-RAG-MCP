# syntax=docker/dockerfile:1
FROM golang:1.26.3-bookworm AS build
WORKDIR /src
ARG REVISION=development
COPY . .
RUN CGO_ENABLED=0 go build -mod=vendor -trimpath \
    -ldflags="-s -w -X knowledge-mcp/internal/knowledge.BuildRevision=${REVISION}" \
    -o /out/knowledge-mcp .

FROM debian:bookworm-slim
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates curl \
    && rm -rf /var/lib/apt/lists/* \
    && install -d -o 65532 -g 65532 /var/lib/knowledge-mcp
COPY --from=build /out/knowledge-mcp /usr/local/bin/knowledge-mcp
WORKDIR /var/lib/knowledge-mcp
USER 65532:65532
EXPOSE 8085 8086
ENTRYPOINT ["/usr/local/bin/knowledge-mcp"]
CMD ["serve"]
