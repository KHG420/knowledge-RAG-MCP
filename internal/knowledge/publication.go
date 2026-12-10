package knowledge

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"unicode/utf8"
)

var ErrPublicationConflict = errors.New("the document or knowledge base changed during publication")

const maxPublishedChunkBytes = 256 << 10

// DocumentPublication contains the artifacts required to make a document visible.
// MySQL publishes them together using the existing tables.
type DocumentPublication struct {
	Meta      DocumentMeta
	Chunks    map[string]string
	Sections  map[string]string
	Index     *ChunksIndex
	Manifest  *ChunkManifest
	RawText   string
	Source    []byte
	SourceExt string
}

func (doc DocumentPublication) validate() error {
	if doc.Meta.Slug == "" || len(doc.Meta.Slug) > 255 || validateComponent(doc.Meta.Slug) != nil {
		return errors.New("invalid document identifier")
	}
	if doc.Index == nil || len(doc.Chunks) == 0 || len(doc.Index.Chunks) != len(doc.Chunks) ||
		len(doc.Source) == 0 || strings.TrimSpace(doc.RawText) == "" {
		return fmt.Errorf("incomplete publication of %q", doc.Meta.Slug)
	}
	seen := make(map[string]struct{}, len(doc.Index.Chunks))
	for _, entry := range doc.Index.Chunks {
		if entry.ID == "" || len(entry.ID) > 10 || validateComponent(entry.ID) != nil ||
			strings.TrimSpace(doc.Chunks[entry.ID]) == "" || len(doc.Chunks[entry.ID]) > maxPublishedChunkBytes {
			return fmt.Errorf("invalid indexed chunk in %q", doc.Meta.Slug)
		}
		if _, exists := seen[entry.ID]; exists {
			return fmt.Errorf("duplicate indexed chunk in %q", doc.Meta.Slug)
		}
		seen[entry.ID] = struct{}{}
		if entry.SectionChunkID != "" && doc.Sections[entry.SectionChunkID] == "" {
			return fmt.Errorf("missing indexed section in %q", doc.Meta.Slug)
		}
	}
	for id, body := range doc.Sections {
		if id == "" || len(id) > 10 || validateComponent(id) != nil || len(body) > maxPublishedChunkBytes {
			return fmt.Errorf("invalid section in %q", doc.Meta.Slug)
		}
	}
	if manifest := doc.Manifest; manifest != nil {
		sourceHash := sha256.Sum256(doc.Source)
		textHash := sha256.Sum256([]byte(doc.RawText))
		if manifest.DocSlug != doc.Meta.Slug || manifest.SourceHash != hex.EncodeToString(sourceHash[:]) ||
			manifest.TextHash != hex.EncodeToString(textHash[:]) {
			return fmt.Errorf("manifest does not match the source of %q", doc.Meta.Slug)
		}
	}
	return nil
}

func (mb *MySQLBackend) lockLibrary(kbName string) error {
	var name string
	return mb.tx.QueryRowContext(mb.ctx, "SELECT name FROM knowledge_bases WHERE name=? FOR UPDATE", kbName).Scan(&name)
}

func (mb *MySQLBackend) lockDocument(kbName, slug string) error {
	var found string
	return mb.tx.QueryRowContext(mb.ctx, "SELECT slug FROM documents WHERE kb_name=? AND slug=? FOR UPDATE", kbName, slug).Scan(&found)
}

func (mb *MySQLBackend) removeDocumentRows(kbName, slug string) error {
	for _, table := range []string{"task_records", "manifests", "documents"} {
		if _, err := mb.exec("DELETE FROM "+table+" WHERE kb_name=? AND slug=?", kbName, slug); err != nil {
			return fmt.Errorf("remove document rows in %s: %w", table, err)
		}
	}
	for _, table := range []string{"inverted_index", "chunks_index", "section_chunks", "chunks"} {
		if _, err := mb.exec("DELETE FROM "+table+" WHERE kb_name=? AND doc_slug=?", kbName, slug); err != nil {
			return fmt.Errorf("remove document rows in %s: %w", table, err)
		}
	}
	_, err := mb.exec("DELETE FROM list_snapshots WHERE kb_name=?", kbName)
	return err
}

func (mb *MySQLBackend) publishDocument(ctx context.Context, kbName, replaces string, doc DocumentPublication) error {
	if err := doc.validate(); err != nil {
		return err
	}
	return mb.transact(ctx, func(tx *MySQLBackend) error {
		if kbName == "" {
			// Preserve the legacy unnamed library for local callers.
			if _, err := tx.exec("INSERT IGNORE INTO knowledge_bases (name, description) VALUES ('', '')"); err != nil {
				return err
			}
		}
		if err := tx.lockLibrary(kbName); err != nil {
			if err == sql.ErrNoRows {
				return ErrPublicationConflict
			}
			return err
		}
		if replaces != "" {
			if err := tx.lockDocument(kbName, replaces); err != nil {
				if err == sql.ErrNoRows {
					return ErrPublicationConflict
				}
				return err
			}
		}
		if err := tx.insertPublication(kbName, doc); err != nil {
			return err
		}
		if replaces != "" {
			if err := tx.removeDocumentRows(kbName, replaces); err != nil {
				return err
			}
		}
		_, err := tx.exec("DELETE FROM list_snapshots WHERE kb_name=?", kbName)
		return err
	})
}

// PublishArchive imports an already validated archive in one transaction.
// A duplicate identifier aborts the import rather than overwriting a document.
func (mb *MySQLBackend) PublishArchive(ctx context.Context, kbName, description, index string, docs []DocumentPublication) error {
	if kbName == "" || validateComponent(kbName) != nil || len(docs) == 0 {
		return errors.New("an archive needs a valid library and at least one complete document")
	}
	for _, doc := range docs {
		if err := doc.validate(); err != nil {
			return err
		}
	}
	return mb.transact(ctx, func(tx *MySQLBackend) error {
		if err := tx.CreateKB(kbName, description); err != nil {
			return err
		}
		if err := tx.lockLibrary(kbName); err != nil {
			return err
		}
		for _, doc := range docs {
			if err := tx.insertPublication(kbName, doc); err != nil {
				return err
			}
		}
		if index != "" {
			if err := tx.WriteIndex(kbName, index); err != nil {
				return err
			}
		}
		_, err := tx.exec("DELETE FROM list_snapshots WHERE kb_name=?", kbName)
		return err
	})
}

func (mb *MySQLBackend) insertPublication(kbName string, doc DocumentPublication) error {
	slug := doc.Meta.Slug
	switch err := mb.lockDocument(kbName, slug); err {
	case nil:
		return ErrPublicationConflict
	case sql.ErrNoRows:
	default:
		return err
	}
	meta := doc.Meta
	meta.ChunkCount = len(doc.Chunks)
	index := *doc.Index
	index.Slug = slug
	index.ChunkCount = len(doc.Chunks)
	index.Checksum = publicationChecksum(doc.Chunks)
	if err := mb.WriteMeta(kbName, slug, &meta); err != nil {
		return err
	}
	for _, entry := range index.Chunks {
		if err := mb.WriteChunk(kbName, slug, entry.ID, doc.Chunks[entry.ID]); err != nil {
			return err
		}
	}
	for id, text := range doc.Sections {
		if err := mb.WriteSectionChunk(kbName, slug, id, text); err != nil {
			return err
		}
	}
	if err := mb.WriteSource(kbName, slug, doc.Source, doc.SourceExt); err != nil {
		return err
	}
	if err := mb.WriteRawText(kbName, slug, doc.RawText); err != nil {
		return err
	}
	if err := mb.WriteChunksIndex(kbName, slug, &index); err != nil {
		return err
	}
	if doc.Manifest != nil {
		if err := mb.WriteManifest(kbName, slug, doc.Manifest); err != nil {
			return err
		}
	}
	return mb.writePublicationPostings(kbName, slug, index.Chunks)
}

func publicationChecksum(chunks map[string]string) string {
	ids := make([]string, 0, len(chunks))
	for id := range chunks {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	hash := sha256.New()
	for _, id := range ids {
		io.WriteString(hash, id)
		io.WriteString(hash, chunks[id])
	}
	return hex.EncodeToString(hash.Sum(nil))
}

func (mb *MySQLBackend) writePublicationPostings(kbName, slug string, chunks []ChunkIndexEntry) error {
	const batchSize = 128
	args := make([]any, 0, batchSize*5)
	flush := func() error {
		if len(args) == 0 {
			return nil
		}
		values := strings.TrimSuffix(strings.Repeat("(?,?,?,?,?),", len(args)/5), ",")
		_, err := mb.exec("INSERT INTO inverted_index (kb_name, term, doc_slug, chunk_id, tf) VALUES "+values, args...)
		args = args[:0]
		return err
	}
	for _, entry := range chunks {
		for _, term := range entry.Terms {
			if utf8.RuneCountInString(term.Term) > 191 {
				continue
			}
			args = append(args, kbName, term.Term, slug, entry.ID, term.Count)
			if len(args) == cap(args) {
				if err := flush(); err != nil {
					return err
				}
			}
		}
	}
	return flush()
}
