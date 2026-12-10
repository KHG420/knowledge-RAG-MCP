# Dokploy deployment

Build the Compose service from a fixed Git revision. Set `KNOWLEDGE_MCP_REVISION` to that SHA. Route `knowledge.oceanpitech.com` to the `knowledge` service on port 8086 for `/mcp` and `/health`. Keep port 8085 on the administrator network or behind an authenticated administration proxy. The Compose configuration publishes neither port directly on the host.

Supply a dedicated MySQL database through `MYSQL_DSN`. Production requires `KNOWLEDGE_MCP_API_TOKEN` for administration and `KNOWLEDGE_MCP_READER_GRANTS` for MCP. Put the credential values in Dokploy's environment settings. The reader settings are a JSON array of objects with `token_sha256` and `knowledge_bases` fields. The digest is the lowercase hexadecimal SHA-256 of the reader's bearer token. Give each reader the explicit names of its permitted libraries. When a credential is authorized for several libraries, the client supplies `kbName` for a search or read.

The production listener uses MCP Streamable HTTP. `knowledge_research` includes bounded passage text, a library-qualified citation, and the document version. `knowledge_read` accepts the returned version to check the citation against the current published document.

Mount the named volume at `/var/lib/knowledge-mcp` for HNSW indexes and task records. MySQL stores published documents, source files, manifests and search data. Back up MySQL and the volume. The health check returns a non-success status when MySQL cannot be reached.

Uploads and archive imports share two admission slots. Production limits each upload request to 32 MiB and each batch to 16 files. Archive import validates up to 5,000 entries and 64 MiB of decompressed content, then commits the whole import. The importer derives database postings from the archived document indexes. An interrupted job can be submitted again, and uncommitted publications roll back.

Manage the embedding configuration in Dokploy. Pin `EMBED_MODEL` and set `EMBED_REVISION` when the underlying model release changes. These variables take precedence over saved model settings. Mismatched vectors are excluded from retrieval. After switching the model, use the existing vector rebuild operation before checking semantic recall. Keyword retrieval remains available while matching vectors are being generated.
