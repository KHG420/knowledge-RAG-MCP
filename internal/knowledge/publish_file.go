package knowledge

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const maxParsedDocumentBytes = 8 << 20

// UploadDocumentContext is used by the HTTP entry point to bound preparation
// and the publication transaction with the same deadline.
func (s *Store) UploadDocumentContext(ctx context.Context, path string, progress ProgressFunc) (DocumentMeta, error) {
	if db, ok := s.backend.(*MySQLBackend); ok {
		return s.publishFile(ctx, db, path, "", progress)
	}
	if err := ctx.Err(); err != nil {
		return DocumentMeta{}, err
	}
	if progress == nil {
		return s.UploadDocument(path)
	}
	return s.UploadDocumentWithProgress(path, progress)
}

func (s *Store) ReplaceDocumentContext(ctx context.Context, slug, path string) (DocumentMeta, error) {
	db, ok := s.backend.(*MySQLBackend)
	if !ok {
		return DocumentMeta{}, errors.New("transactional replacement requires MySQL")
	}
	meta, err := db.ReadMeta(s.kbName, slug)
	if err != nil {
		return DocumentMeta{}, err
	}
	return s.publishFile(ctx, db, path, slug, nil, meta.Tags...)
}

func (s *Store) publishFile(ctx context.Context, db *MySQLBackend, path, replaces string, progress ProgressFunc, tags ...string) (DocumentMeta, error) {
	return s.publishIdentified(ctx, db, path, replaces, "", progress, tags...)
}

// ImportClaimFeedback uses a stable identifier for idempotent, insert-only
// publication. It cannot replace another document or revive old approvals.
func (s *Store) ImportClaimFeedback(ctx context.Context, path, key string) (DocumentMeta, error) {
	db, ok := s.backend.(*MySQLBackend)
	base := strings.TrimSuffix(filepath.Base(path), ".md")
	decoded, err := hex.DecodeString(key)
	if !ok || s.kbName != ClaimLibrary || err != nil || len(decoded) != 32 || !strings.HasPrefix(base, "claim-reply-") || s.ValidateComponent(base) != nil {
		return DocumentMeta{}, ErrPublicationConflict
	}
	slug := base + "-feedback-" + key
	if _, err := os.Stat(s.reviewPath(slug)); !errors.Is(err, os.ErrNotExist) || s.IsTombstoned(slug) {
		return DocumentMeta{}, ErrPublicationConflict
	}
	return s.publishIdentified(ctx, db, path, "", slug, nil, "已发复盘", "脱敏改写")
}

func (s *Store) publishIdentified(ctx context.Context, db *MySQLBackend, path, replaces, fixed string, progress ProgressFunc, tags ...string) (DocumentMeta, error) {
	report := func(stage, status string) {
		if progress != nil {
			progress(ProgressEvent{Stage: stage, Status: status})
		}
	}
	report(StageParsing, "started")
	file, err := os.Open(path)
	if err != nil {
		return DocumentMeta{}, err
	}
	maxBytes := int64(min(500, max(1, s.GetUploadMaxSizeMB()))) << 20
	source, readErr := io.ReadAll(io.LimitReader(file, maxBytes+1))
	if err := errors.Join(readErr, file.Close()); err != nil {
		return DocumentMeta{}, err
	}
	if len(source) == 0 || int64(len(source)) > maxBytes {
		return DocumentMeta{}, errors.New("source file is empty or exceeds the upload limit")
	}
	body, err := ParseFile(ctx, path)
	if err != nil {
		return DocumentMeta{}, err
	}
	if len(body) > maxParsedDocumentBytes {
		return DocumentMeta{}, errors.New("parsed document exceeds the text limit")
	}
	report(StageParsing, "done")

	report(StageChunking, "started")
	fine, sections := ChunkTextHierarchical(body)
	if len(fine) == 0 {
		return DocumentMeta{}, errors.New("document produced no searchable text")
	}
	if s.embedder != nil {
		var restore func()
		if s.gpuScheduler != nil {
			restore = s.gpuScheduler.PrepareForEmbedding()
			defer restore()
		}
		if merged, err := MergeSemanticNeighbors(ctx, fine, s.embedder, loadChunkParams().semanticThreshold); err == nil && len(merged) != 0 {
			fine = merged
		}
	}
	report(StageChunking, "done")
	base := SlugFromPath(path)
	if len(base) > 200 {
		base = base[:200]
	}
	slug := fixed
	if slug == "" {
		slug = base + "-" + strings.ToLower(rand.Text())
	}
	ext := strings.ToLower(filepath.Ext(path))
	meta := DocumentMeta{
		Slug: slug, OriginalName: filepath.Base(path), SourceType: strings.TrimPrefix(ext, "."),
		AddedAt: time.Now().Truncate(time.Second), ChunkCount: len(fine), TotalChars: len(body), Tags: tags,
	}
	meta.Title, meta.Authors, meta.Abstract = ExtractPaperMeta(body)
	meta.IsPaper = meta.Title != "" || len(meta.Authors) != 0 || meta.Abstract != ""
	report(StageIndexing, "started")
	doc := DocumentPublication{
		Meta: meta, Chunks: make(map[string]string, len(fine)), Sections: make(map[string]string, len(sections)),
		Index: s.prepareChunksIndex(ctx, slug, fine, sections), Source: source, SourceExt: ext, RawText: body,
	}
	sourceHash := sha256.Sum256(source)
	textHash := sha256.Sum256([]byte(body))
	doc.Manifest = NewChunkManifest(slug, hex.EncodeToString(sourceHash[:]), hex.EncodeToString(textHash[:]), fine, sections)
	for i, chunk := range fine {
		doc.Chunks[doc.Index.Chunks[i].ID] = chunk.Content
	}
	for i, section := range sections {
		doc.Sections[fmt.Sprintf("S%02d", i)] = section.Content
	}
	if err := ctx.Err(); err != nil {
		return DocumentMeta{}, err
	}
	// The shared local lock coordinates in-process cache/HNSW updates. MySQL
	// additionally serializes publication and deletion across service replicas.
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := db.publishDocument(ctx, s.kbName, replaces, doc); err != nil {
		return DocumentMeta{}, err
	}
	if replaces != "" {
		s.InvalidateDoc(replaces)
	}
	s.InvalidateDoc(slug)
	s.refreshPublishedVectors(slug, replaces, doc.Index)
	if err := s.updateIndex(slug, meta); err != nil {
		s.logger.Warnf("refresh library index: %v", err)
	}
	report(StageIndexing, "done")
	report(StageComplete, "done")
	return meta, nil
}
