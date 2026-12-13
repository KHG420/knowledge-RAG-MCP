package knowledge

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
)

// ErrPassageUnavailable identifies a result that is no longer published.
var ErrPassageUnavailable = errors.New("published passage is unavailable")

const MaxPassageRunes = 4096

// ResearchPassage rechecks the document and retrieves the exact body of a hit.
// In MySQL this reads the active rows together and bypasses Redis.
func (s *Store) ResearchPassage(ctx context.Context, slug, chunkID string, limit int) (DocumentInfo, string, bool, error) {
	if limit <= 0 || limit > MaxPassageRunes {
		limit = MaxPassageRunes
	}
	if err := ctx.Err(); err != nil {
		return DocumentInfo{}, "", false, err
	}
	if s.tombstoneManager == nil {
		manager := NewTombstoneManager(s.getTombstoneDir())
		if err := manager.Init(); err != nil {
			return DocumentInfo{}, "", false, fmt.Errorf("verify publication status: %w", err)
		}
		s.tombstoneManager = manager
	}
	if s.tombstoneManager.IsTombstoned(slug) {
		return DocumentInfo{}, "", false, ErrPassageUnavailable
	}
	var doc DocumentInfo
	var content string
	if db, ok := s.backend.(*MySQLBackend); ok {
		doc.ID = slug
		err := db.db.QueryRowContext(ctx, `
			SELECT d.title, d.original_name, d.source_type, x.checksum, LEFT(c.content, ?)
			FROM documents d
			JOIN chunks_index x ON x.kb_name=d.kb_name AND x.doc_slug=d.slug
			JOIN chunks c ON c.kb_name=d.kb_name AND c.doc_slug=d.slug
			WHERE d.kb_name=? AND d.slug=? AND c.chunk_id=?
			  AND d.source_data IS NOT NULL AND d.raw_text IS NOT NULL`,
			limit+1, s.kbName, slug, chunkID).
			Scan(&doc.Title, &doc.OriginalName, &doc.Type, &doc.Version, &content)
		if errors.Is(err, sql.ErrNoRows) {
			return doc, "", false, ErrPassageUnavailable
		}
		if err != nil {
			return doc, "", false, fmt.Errorf("load published passage: %w", err)
		}
	} else {
		meta, err := s.backend.ReadMeta(s.kbName, slug)
		if err != nil || meta == nil {
			return doc, "", false, ErrPassageUnavailable
		}
		doc = DocumentInfo{ID: slug, Title: meta.Title, OriginalName: meta.OriginalName, Type: meta.SourceType}
		if index, err := s.backend.ReadChunksIndex(s.kbName, slug); err == nil && index != nil {
			doc.Version = index.Checksum
		}
		content, err = s.backend.ReadChunk(s.kbName, slug, chunkID)
		if err != nil {
			return doc, "", false, ErrPassageUnavailable
		}
	}
	if doc.Version == "" {
		doc.Version = slug
	}
	if !s.CanRetrieve(slug, doc.Version) {
		return DocumentInfo{}, "", false, ErrNotReleased
	}
	text, truncated := LimitPassage(content, limit)
	return doc, text, truncated, nil
}

func LimitPassage(text string, limit int) (string, bool) {
	runes := 0
	for i := range text {
		if runes == limit {
			return text[:i], true
		}
		runes++
	}
	return text, false
}

func PassageCitation(library, slug, version, chunk string) string {
	return url.PathEscape(library) + "/" + url.PathEscape(slug) + "@" +
		url.PathEscape(version) + "#" + url.PathEscape(chunk)
}
