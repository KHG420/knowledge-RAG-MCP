# Knowledge RAG on Dokploy

Deploy `compose.yaml` as one Docker Compose release on the GPU node after the Linux/amd64 images are loaded there. The release uses a local application image tagged with the Git commit and local, verified Python, MariaDB and Redis images. Set `KNOWLEDGE_RELEASE_SHA`, `KNOWLEDGE_MODEL_IMAGE`, `KNOWLEDGE_MARIADB_IMAGE`, `KNOWLEDGE_REDIS_IMAGE` and `KNOWLEDGE_ROOT`. Set `KNOWLEDGE_BACKEND_SUBNET` to an unused private subnet after checking the node's routes and Docker networks.

Build the Linux application from the pinned source with vendored dependencies, then place the binary next to this directory's Dockerfile in a staging build context.

```sh
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -mod=vendor -trimpath \
  -ldflags="-s -w -X knowledge-mcp/internal/knowledge.BuildRevision=${KNOWLEDGE_RELEASE_SHA}" \
  -o "$staging/knowledge-mcp" .
```

Build the application image with `RUNTIME_BASE` set to the verified local Python image and `REVISION` set to the same Git commit. Record the loaded image IDs and the source manifests in the release receipt. The Compose file uses those local tags with pulling disabled.

The deployment directory on the node contains these private inputs.

| Path | Contents |
| --- | --- |
| `runtime/ollama` | Ollama 0.32.0 binary and CUDA 12 runtime libraries, in `bin` and `lib/ollama` |
| `runtime/embedding-models` | Ollama manifest and blobs for Qwen3 embedding `q4_k_m` |
| `runtime/python-deps` | Linux/amd64 Python 3.13 packages, including Torch 2.6.0 with CUDA 12.4 |
| `runtime/services` | Existing host `reranker-server.py` and MinerU `main.py`, plus `run-mineru.py` from this directory |
| `runtime/reranker-model` | Reranker snapshot under `models/Qwen--Qwen3-Reranker-0.6B/snapshots/master` |
| `runtime/mineru-model` | MinerU2.5-Pro snapshot |
| `secrets` | `knowledge-mcp.toml`, `mariadb-password`, `mariadb-root-password` and `redis.conf` |

Set the Knowledge MCP config to production mode. Give the management API its own token and grant each MCP reader access to its named libraries using token digests. Use Ollama at `http://ollama:11434/api/embed` with 2560 dimensions, the reranker at `http://reranker:11435/rerank`, and MinerU at `http://docparser:8000/pdf_to_md`. The scheduler sleep URLs are the respective Ollama `/api/generate` and Python `/sleep` endpoints. Compose supplies the explicit private address allowlist and Ollama unload body. Mount the config read-only for UID 65532. Keep the deployment directory private and preserve MariaDB and application volumes when redeploying.

The five dependencies use the internal backend network. Map the domain to service `knowledge` port 8086. Add a route for `/manage` to the same service on port 8085 and enable prefix stripping. Set `KNOWLEDGE_MCP_MANAGEMENT_ORIGIN` to the public HTTPS origin. Browser login uses username `admin` and the deployment's management token. The browser sends credentials under `/manage/`, and writes require the configured origin. Verify application revision, scoped retrieval and management authentication after publishing the routes.
