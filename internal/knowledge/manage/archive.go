package manage

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"
	"knowledge-mcp/internal/knowledge"
)

const (
	maxArchiveBytes   = 64 << 20
	maxArchiveEntries = 5000
)

type publicationArchive struct {
	description string
	index       string
	documents   []knowledge.DocumentPublication
}

func decodePublicationArchive(ctx context.Context, archive *zip.Reader) (publicationArchive, error) {
	var result publicationArchive
	if len(archive.File) > maxArchiveEntries {
		return result, errors.New("archive contains too many entries")
	}
	var remaining int64 = maxArchiveBytes
	docs := make(map[string]map[string][]byte)
	seen := make(map[string]struct{}, len(archive.File))
	for _, entry := range archive.File {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		if entry.FileInfo().IsDir() {
			continue
		}
		name := entry.Name
		if path.Clean(name) != name || path.IsAbs(name) || strings.HasPrefix(name, "../") ||
			strings.ContainsAny(name, "\\\x00") || !entry.Mode().IsRegular() {
			return result, errors.New("archive contains an invalid stored path")
		}
		if _, exists := seen[name]; exists {
			return result, errors.New("archive contains duplicate entries")
		}
		seen[name] = struct{}{}
		// Postings and list snapshots are derived from the validated documents.
		// A backup also cannot schedule previously running ingestion jobs.
		if name == "INVERTED.gob" || name == "LIST_SNAPSHOT.json" || strings.HasSuffix(name, "/TASK.json") {
			continue
		}
		data, err := readArchiveEntry(entry, remaining)
		if err != nil {
			return result, err
		}
		remaining -= int64(len(data))
		switch name {
		case "kb.json":
			var meta struct {
				Description string `json:"description"`
			}
			if err := json.Unmarshal(data, &meta); err != nil {
				return result, errors.New("invalid knowledge base metadata in archive")
			}
			result.description = meta.Description
		case "INDEX.md":
			result.index = string(data)
		default:
			slug, name, found := strings.Cut(name, "/")
			if !found {
				continue
			}
			if docs[slug] == nil {
				docs[slug] = make(map[string][]byte)
			}
			docs[slug][name] = data
		}
	}

	slugs := make([]string, 0, len(docs))
	for slug := range docs {
		slugs = append(slugs, slug)
	}
	slices.Sort(slugs)
	for _, slug := range slugs {
		doc, err := archiveDocument(slug, docs[slug])
		if err != nil {
			return result, err
		}
		result.documents = append(result.documents, doc)
	}
	if len(result.documents) == 0 {
		return result, errors.New("archive contains no documents")
	}
	return result, nil
}

func readArchiveEntry(entry *zip.File, remaining int64) ([]byte, error) {
	if entry.UncompressedSize64 > uint64(remaining) {
		return nil, errors.New("archive exceeds the decompressed size limit")
	}
	file, err := entry.Open()
	if err != nil {
		return nil, errors.New("archive entry could not be opened")
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, remaining+1))
	if err != nil {
		return nil, errors.New("archive contains a corrupt entry")
	}
	if int64(len(data)) > remaining {
		return nil, errors.New("archive exceeds the decompressed size limit")
	}
	return data, nil
}

func archiveDocument(slug string, files map[string][]byte) (knowledge.DocumentPublication, error) {
	doc := knowledge.DocumentPublication{
		Chunks: make(map[string]string), Sections: make(map[string]string),
		Index: &knowledge.ChunksIndex{}, RawText: string(files["document.md"]),
	}
	if err := json.Unmarshal(files["meta.json"], &doc.Meta); err != nil {
		return doc, fmt.Errorf("invalid document metadata for %q", slug)
	}
	doc.Meta.Slug = slug
	if _, err := toml.Decode(string(files["CHUNKS.toml"]), doc.Index); err != nil {
		return doc, fmt.Errorf("invalid search index for %q", slug)
	}
	if data := files["MANIFEST.json"]; len(data) != 0 {
		manifest, err := knowledge.UnmarshalChunkManifest(data)
		if err != nil {
			return doc, fmt.Errorf("invalid source manifest for %q", slug)
		}
		doc.Manifest = manifest
	}
	for name, data := range files {
		if id, ok := strings.CutPrefix(name, "chunks/sections/"); ok && strings.HasSuffix(id, ".md") {
			doc.Sections[strings.TrimSuffix(id, ".md")] = string(data)
		} else if id, ok := strings.CutPrefix(name, "chunks/"); ok && strings.HasSuffix(id, ".md") {
			doc.Chunks[strings.TrimSuffix(id, ".md")] = string(data)
		} else if name == "source" || strings.HasPrefix(name, "source.") {
			if doc.Source != nil || strings.Contains(name, "/") {
				return doc, fmt.Errorf("ambiguous original source for %q", slug)
			}
			doc.Source = data
			doc.SourceExt = strings.TrimPrefix(name, "source")
		}
	}
	if len(doc.Source) == 0 || len(doc.Index.Chunks) == 0 || strings.TrimSpace(doc.RawText) == "" {
		return doc, fmt.Errorf("archive document %q is incomplete", slug)
	}
	return doc, nil
}
