package knowledge

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"knowledge-mcp/internal/knowledge/search/retrieval"
	"knowledge-mcp/internal/logging"
)

// Embedder generates dense vector representations for text passages.
type Embedder interface {
	// Embed returns a list of vectors, one per input text.
	Embed(ctx context.Context, texts []string) ([][]float32, error)
	// Dim returns the dimensionality of the embedding vectors.
	Dim() int
}

// OpenAIEmbedder calls an OpenAI-compatible /v1/embeddings API.
type OpenAIEmbedder struct {
	endpointURL string // full embedding API endpoint URL
	apiKey      string
	model       string
	revision    string
	dim         atomic.Int64
	dimOnce     sync.Once // protects first-write of dim from auto-detection
	client      *http.Client
	logger      *logging.Logger
}

// EndpointURL returns the configured embedding API endpoint.
func (e *OpenAIEmbedder) EndpointURL() string { return e.endpointURL }

// Model returns the configured embedding model name.
func (e *OpenAIEmbedder) Model() string { return e.model }

func (e *OpenAIEmbedder) EmbeddingIdentity() string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(e.endpointURL+"\x00"+e.model+"\x00"+e.revision)))
}

// EmbeddingIdentity is empty for local legacy and test embedders.
func EmbeddingIdentity(embedder Embedder) string {
	if identified, ok := embedder.(interface{ EmbeddingIdentity() string }); ok {
		return identified.EmbeddingIdentity()
	}
	return ""
}

func WithEmbeddingRevision(revision string) OpenAIEmbedderOption {
	return func(e *OpenAIEmbedder) { e.revision = revision }
}

// OpenAIEmbedderOption configures an OpenAIEmbedder.
type OpenAIEmbedderOption func(*OpenAIEmbedder)

// WithEndpointURL sets the full embedding API endpoint URL.
func WithEndpointURL(url string) OpenAIEmbedderOption {
	return func(e *OpenAIEmbedder) {
		e.endpointURL = strings.TrimRight(url, "/")
	}
}

// WithAPIKey sets the API key.
func WithAPIKey(key string) OpenAIEmbedderOption {
	return func(e *OpenAIEmbedder) {
		e.apiKey = key
	}
}

// WithModel sets the embedding model name.
func WithModel(model string) OpenAIEmbedderOption {
	return func(e *OpenAIEmbedder) {
		e.model = model
	}
}

// WithDim sets the vector dimension. When 0 (default), the embedder tries to
// detect it from the first API response.
func WithDim(dim int) OpenAIEmbedderOption {
	return func(e *OpenAIEmbedder) {
		e.dim.Store(int64(dim))
	}
}

// WithEmbedLogger sets the logger on the embedder.
func WithEmbedLogger(l *logging.Logger) OpenAIEmbedderOption {
	return func(e *OpenAIEmbedder) {
		e.logger = l
	}
}

// NewOpenAIEmbedder returns an OpenAI-compatible Embedder.
// Defaults: model "bge-m3".
func NewOpenAIEmbedder(opts ...OpenAIEmbedderOption) *OpenAIEmbedder {
	e := &OpenAIEmbedder{
		model: "bge-m3",
		client: &http.Client{
			Timeout: 30 * time.Second,
		},
		logger: logging.NewNopLogger(),
	}
	for _, opt := range opts {
		opt(e)
	}
	return e
}

type embedRequest struct {
	Input []string `json:"input"`
	Model string   `json:"model"`
}

type embedResponse struct {
	Data []struct {
		Embedding []float64 `json:"embedding"` // API returns float64 in JSON
		Index     int       `json:"index"`
	} `json:"data"`

	// Embeddings supports the Ollama /api/embed response format where
	// vectors are returned as a flat 2D array keyed by "embeddings".
	Embeddings [][]float64 `json:"embeddings"`

	// RawError captures the provider-specific error field so decodeAPIError
	// can normalise both OpenAI object and Ollama string formats.
	RawError json.RawMessage `json:"error,omitempty"`

	APIError *struct {
		Message string `json:"message"`
		Type    string `json:"type"`
	} `json:"-"` // populated manually after decode

	Usage struct {
		TotalTokens int `json:"total_tokens"`
	} `json:"usage"`
}

// decodeAPIError normalises the provider-specific error field into APIError.
func (r *embedResponse) decodeAPIError() {
	if len(r.RawError) == 0 {
		return
	}
	// Try OpenAI object format: {"message":"...","type":"..."}
	r.APIError = &struct {
		Message string `json:"message"`
		Type    string `json:"type"`
	}{}
	if json.Unmarshal(r.RawError, r.APIError) == nil && r.APIError.Message != "" {
		return
	}
	// Try Ollama string format: "model not found"
	var msg string
	if json.Unmarshal(r.RawError, &msg) == nil && msg != "" {
		r.APIError = &struct {
			Message string `json:"message"`
			Type    string `json:"type"`
		}{Message: msg, Type: "ollama_error"}
	}
}

// maxTokensPerBatch is the approximate token limit per embedding API request.
// bge-m3 supports up to 8192 tokens per request; we leave headroom for safety.
const maxTokensPerBatch = 6000

// Embed sends texts to the embedding API and returns vectors as float32 slices.
// When the total token count across all texts exceeds maxTokensPerBatch, texts
// are split into multiple API requests and the results are merged in order.
func (e *OpenAIEmbedder) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	if len(texts) == 0 {
		return nil, nil
	}

	// Single text optimization: no batching needed.
	if len(texts) == 1 {
		return e.embedBatch(ctx, texts)
	}

	var allVectors [][]float32
	var batch []string
	batchTokens := 0

	for _, text := range texts {
		tokens := len(retrieval.Tokens(text))
		if batchTokens+tokens > maxTokensPerBatch && len(batch) > 0 {
			vectors, err := e.embedBatch(ctx, batch)
			if err != nil {
				return nil, fmt.Errorf("embed batch (%d texts): %w", len(batch), err)
			}
			allVectors = append(allVectors, vectors...)
			batch = nil
			batchTokens = 0
		}
		batch = append(batch, text)
		batchTokens += tokens
	}

	// Flush remaining batch.
	if len(batch) > 0 {
		vectors, err := e.embedBatch(ctx, batch)
		if err != nil {
			return nil, fmt.Errorf("embed batch (%d texts): %w", len(batch), err)
		}
		allVectors = append(allVectors, vectors...)
	}

	return allVectors, nil
}

// embedBatch sends a single batch of texts to the embedding API.
func (e *OpenAIEmbedder) embedBatch(ctx context.Context, texts []string) ([][]float32, error) {
	if len(texts) == 0 {
		return nil, nil
	}

	body := embedRequest{
		Input: texts,
		Model: e.model,
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("embed marshal: %w", err)
	}

	u := e.endpointURL
	start := time.Now()
	e.logger.Infof("[embed] POST %s model=%s texts=%d", u, e.model, len(texts))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(payload))
	if err != nil {
		return nil, fmt.Errorf("embed request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if e.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+e.apiKey)
	}

	resp, err := e.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("embed api: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		rbody, _ := io.ReadAll(resp.Body)
		e.logger.Errorf("[embed] FAIL status=%d body=%s", resp.StatusCode, strings.TrimSpace(string(rbody)))
		return nil, fmt.Errorf("embed api status %d: %s", resp.StatusCode, strings.TrimSpace(string(rbody)))
	}

	e.logger.Infof("[embed] OK model=%s texts=%d elapsed=%s", e.model, len(texts), time.Since(start))

	var result embedResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("embed decode: %w", err)
	}
	result.decodeAPIError()

	// Check for API-level errors (e.g. Ollama returns 200 + {"error": {...}}).
	if result.APIError != nil && result.APIError.Message != "" {
		return nil, fmt.Errorf("embed api error: %s (%s)", result.APIError.Message, result.APIError.Type)
	}

	// Map by index to preserve order.
	vectors := make([][]float32, len(texts))
	for _, d := range result.Data {
		if d.Index >= 0 && d.Index < len(texts) {
			vec := make([]float32, len(d.Embedding))
			for i, v := range d.Embedding {
				vec[i] = float32(v)
			}
			vectors[d.Index] = vec
		}
	}

	// Fallback: Ollama /api/embed returns vectors as a flat 2D array
	// under the "embeddings" key rather than OpenAI's "data" format.
	if len(result.Data) == 0 && len(result.Embeddings) > 0 {
		for i, emb := range result.Embeddings {
			if i < len(texts) && len(emb) > 0 {
				vec := make([]float32, len(emb))
				for j, v := range emb {
					vec[j] = float32(v)
				}
				vectors[i] = vec
			}
		}
	}

	// Validate: server returned 200 OK but no data in any format.
	if len(result.Data) == 0 && len(result.Embeddings) == 0 && len(texts) > 0 {
		// If there was a provider-level error, surface it.
		if result.APIError != nil && result.APIError.Message != "" {
			return nil, fmt.Errorf("embed api error: %s", result.APIError.Message)
		}
		return nil, fmt.Errorf("embed: server returned 200 OK with no embedding data (%d texts sent)", len(texts))
	}

	// Detect dimension from first response (thread-safe via sync.Once).
	if len(vectors) > 0 && len(vectors[0]) > 0 {
		e.dimOnce.Do(func() {
			e.dim.Store(int64(len(vectors[0])))
		})
	}

	return vectors, nil
}

// Probe checks connectivity to the embedding API by sending a single text.
func (e *OpenAIEmbedder) Probe(ctx context.Context) error {
	_, err := e.Embed(ctx, []string{"test"})
	return err
}

// Dim returns the embedding dimension.
func (e *OpenAIEmbedder) Dim() int {
	return int(e.dim.Load())
}

// MockEmbedder returns random-ish vectors for testing and when no embedding
// service is available. The vectors are deterministic for a given text.
type MockEmbedder struct {
	dim    int
	rngIdx int
}

// NewMockEmbedder returns a MockEmbedder with the given dimension.
func NewMockEmbedder(dim int) *MockEmbedder {
	if dim <= 0 {
		dim = 4 // small default for tests
	}
	return &MockEmbedder{dim: dim}
}

// Embed generates deterministic pseudo-random vectors based on text hash.
func (m *MockEmbedder) Embed(_ context.Context, texts []string) ([][]float32, error) {
	vectors := make([][]float32, len(texts))
	for i, text := range texts {
		vec := make([]float32, m.dim)
		h := hashString(text)
		for j := range vec {
			// Deterministic value based on text and dimension.
			vec[j] = float32(h%256) / 256.0
			h = h*31 + int64(j)
		}
		vectors[i] = vec
	}
	return vectors, nil
}

// Dim returns the mock dimension.
func (m *MockEmbedder) Dim() int {
	return m.dim
}

// hashString produces a deterministic 64-bit hash of a string.
func hashString(s string) int64 {
	var h int64 = 5381
	for _, r := range s {
		h = ((h << 5) + h) + int64(r)
	}
	return h
}

// cosineSimilarity computes the cosine similarity between two float64 vectors.
func cosineSimilarity(a, b []float64) float64 {
	if len(a) != len(b) || len(a) == 0 {
		return 0
	}
	var dot, normA, normB float64
	for i := range a {
		dot += a[i] * b[i]
		normA += a[i] * a[i]
		normB += b[i] * b[i]
	}
	if normA == 0 || normB == 0 {
		return 0
	}
	return dot / (math.Sqrt(normA) * math.Sqrt(normB))
}

// Reranker scores query-document pairs using a cross-encoder model,
// producing more accurate relevance scores than standalone embedding similarity.
type Reranker interface {
	// Rerank takes a query and a list of document texts and returns
	// relevance scores (higher = more relevant).
	Rerank(ctx context.Context, query string, documents []string) ([]float64, error)
}

// MockReranker returns similarity-based scores for testing. It computes a
// simple token-overlap score between the query and each document.
type MockReranker struct{}

// Rerank returns mock relevance scores based on word overlap between the
// query and each document.
func (MockReranker) Rerank(_ context.Context, query string, documents []string) ([]float64, error) {
	queryLower := strings.ToLower(query)
	queryWords := strings.Fields(queryLower)
	wordSet := map[string]bool{}
	for _, w := range queryWords {
		wordSet[w] = true
	}

	scores := make([]float64, len(documents))
	for i, doc := range documents {
		docLower := strings.ToLower(doc)
		matches := 0
		for w := range wordSet {
			if strings.Contains(docLower, w) {
				matches++
			}
		}
		if len(wordSet) > 0 {
			scores[i] = float64(matches) / float64(len(wordSet))
		}
	}
	return scores, nil
}

// SetReranker configures the cross-encoder reranker on the store. When set,
// HybridSearch applies reranking to its top-K results for improved precision.
func (s *Store) SetReranker(r Reranker) {
	s.reranker = r
	if s.searchEngine != nil {
		s.searchEngine.SetReranker(r)
	}
}

// SetRerankCandidateLimit sets the maximum number of candidates passed to the
// reranker. Default 0 means use the legacy limit*2 heuristic. Set to 100 or more
// for a proper "wide recall → fine rerank" two-stage pipeline.
func (s *Store) SetRerankCandidateLimit(n int) {
	s.rerankCandidateLimit = n
	if s.searchEngine != nil {
		s.searchEngine.SetRerankCandidateLimit(n)
	}
}

// SetRerankBatchSize sets the maximum number of documents per reranker request.
// When candidates exceed this threshold, they are split into batches to avoid
// timeouts on slow reranker models. Default is 20. Set to 0 to disable batching.
func (s *Store) SetRerankBatchSize(n int) {
	s.rerankBatchSize = n
	if s.searchEngine != nil {
		s.searchEngine.SetRerankBatchSize(n)
	}
}

// SetEmbedder configures the vector embedder on the store. When set, uploaded
// documents will have their chunk vectors pre-computed and stored in the index,
// enabling hybrid (BM25 + dense) search.
func (s *Store) SetEmbedder(e Embedder) {
	s.embedder = e
	if s.vectorIndex != nil && !s.vectorIndex.SupportsEmbedder(e) {
		s.vectorIndex = nil
	}
	if s.searchEngine != nil {
		s.searchEngine.SetEmbedder(e)
	}
}

// Embedder returns the configured vector embedder, or nil if none.
func (s *Store) Embedder() Embedder {
	return s.embedder
}

// SetSearchLogger configures an optional search logger on the store. When set,
// every Search/HybridSearch call records query metadata to the logger. A nil
// logger is silently ignored.
func (s *Store) SetSearchLogger(l SearchLogger) {
	s.searchLogger = l
	if s.searchEngine != nil {
		s.searchEngine.SetSearchLogger(l)
	}
}

// EmbedderInfo returns information about the configured embedder, or nil if none.
func (s *Store) EmbedderInfo() map[string]any {
	if s.embedder == nil {
		return nil
	}
	info := map[string]any{
		"dim": s.embedder.Dim(),
	}
	if oe, ok := s.embedder.(*OpenAIEmbedder); ok {
		info["endpointURL"] = oe.endpointURL
		info["model"] = oe.model
	}
	return info
}

// RerankerInfo returns information about the configured reranker, or nil if none.
func (s *Store) RerankerInfo() map[string]any {
	if s.reranker == nil {
		return nil
	}
	if ir, ok := s.reranker.(*InfinityReranker); ok {
		return map[string]any{
			"endpointURL": ir.endpointURL,
			"model":       ir.model,
		}
	}
	return map[string]any{"type": "custom"}
}

// RerankCandidateLimit returns the configured reranker candidate limit.
func (s *Store) RerankCandidateLimit() int {
	return s.rerankCandidateLimit
}
