package main

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	"knowledge-mcp/internal/knowledge"
	"knowledge-mcp/internal/logging"
)

// evidenceUnknown is reported for evidence dimensions the read path cannot
// evaluate without the caller's question (answer relevance and completeness).
// Reporting a structural guess as "high"/"complete" would be a false claim.
const evidenceUnknown = "unknown"

func registerRead(s *server.MCPServer, store *knowledge.Store, logger *logging.Logger) {
	tool := mcp.NewTool("knowledge_read",
		mcp.WithDescription(store.ToolReadDesc()),
		mcp.WithString("docSlug",
			mcp.Required(),
			mcp.Description("Document slug (from list/search results)."),
		),
		mcp.WithString("chunkID",
			mcp.Required(),
			mcp.Description("Chunk identifier (e.g. '005'). From search results."),
		),
		mcp.WithNumber("context",
			mcp.Description("Number of adjacent chunks to include before and after. Default 0, max 5."),
		),
		mcp.WithString("level",
			mcp.Description("Read granularity: 'chunk' (default) or 'section'."),
			mcp.Enum("chunk", "section"),
		),
		mcp.WithString("kbName",
			mcp.Description(store.ToolReadKbNameDesc()),
		),
		mcp.WithString("version", mcp.Description("Expected document version from search results.")),
	)

	s.AddTool(tool, func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		docSlug := getString(req, "docSlug")
		chunkID := getString(req, "chunkID")
		if docSlug == "" || chunkID == "" {
			return mcp.NewToolResultError("docSlug and chunkID are required"), nil
		}

		// Path-traversal guard: reject ".." in user-supplied path components.
		for _, v := range []string{docSlug, chunkID} {
			if !isPathSafe(v) {
				return mcp.NewToolResultError(fmt.Sprintf("invalid parameter %q", v)), nil
			}
		}

		kbName := getString(req, "kbName")
		scope := knowledge.ReaderLibraries(ctx)
		if scope != nil && kbName == "" && len(scope) == 1 {
			kbName = scope[0]
		}
		if scope != nil && (kbName == "" || !slices.Contains(scope, kbName)) {
			return mcp.NewToolResultError("select a knowledge base authorized for this credential"), nil
		}
		if kbName != "" && (!isPathSafe(kbName) || store.ValidateComponent(kbName) != nil) {
			return mcp.NewToolResultError(fmt.Sprintf("invalid kbName %q", kbName)), nil
		}

		ctxCount := 0
		if v, ok := req.Params.Arguments["context"].(float64); ok {
			ctxCount = int(v)
			if ctxCount < 0 {
				ctxCount = 0
			}
			if ctxCount > 5 {
				ctxCount = 5
			}
		}

		section := strings.EqualFold(getString(req, "level"), "section")
		if kbName != "" {
			view := store.WithKB(kbName)
			doc, body, truncated, err := view.ResearchPassage(ctx, docSlug, chunkID, knowledge.MaxPassageRunes)
			version := getString(req, "version")
			if err != nil || (version != "" && version != doc.Version) {
				return mcp.NewToolResultError("the cited passage is unavailable or has changed; repeat the search"), nil
			}
			if section || ctxCount > 0 {
				if section {
					body, err = readSection(view, docSlug, chunkID)
				} else {
					body, err = view.ReadChunkContext(docSlug, chunkID, ctxCount)
				}
				if err != nil {
					return mcp.NewToolResultError("the requested context could not be read"), nil
				}
				body, truncated = knowledge.LimitPassage(body, knowledge.MaxPassageRunes)
			}
			ev := knowledge.EvidenceChunk{
				KBName: kbName, Document: doc, Location: passageLocation(view, docSlug, chunkID),
				Content: body, Truncated: truncated,
				CitationID: knowledge.PassageCitation(kbName, docSlug, doc.Version, chunkID),
				Evidence: knowledge.EvidenceMeta{
					SourceConfidence: "exact_section", AnswerRelevance: evidenceUnknown, Completeness: evidenceUnknown,
				},
			}
			data, err := json.MarshalIndent(ev, "", "  ")
			return mcp.NewToolResultText(string(data)), err
		}
		if getString(req, "version") != "" {
			return mcp.NewToolResultError("kbName is required when checking a document version"), nil
		}
		if section {
			text, err := tryReadSection(store, kbName, docSlug, chunkID)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			logger.WithModule("tool").Debugf("knowledge_read: section slug=%q chunk=%q kb=%q ok", docSlug, chunkID, kbName)
			evidence, _ := buildEvidenceJSON(store, kbName, docSlug, chunkID, text)
			return mcp.NewToolResultText(evidence), nil
		}

		text, err := tryReadChunk(store, kbName, docSlug, chunkID, ctxCount)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		logger.WithModule("tool").Debugf("knowledge_read: chunk slug=%q chunk=%q ctx=%d kb=%q textlen=%d", docSlug, chunkID, ctxCount, kbName, len(text))
		evidence, _ := buildEvidenceJSON(store, kbName, docSlug, chunkID, text)
		return mcp.NewToolResultText(evidence), nil
	})
}

func passageLocation(view *knowledge.Store, slug, chunkID string) knowledge.LocationInfo {
	location := knowledge.LocationInfo{ChunkID: chunkID}
	index, err := view.ReadChunksIndex(slug)
	if err == nil && index != nil {
		for _, entry := range index.Chunks {
			if entry.ID == chunkID {
				location.Section = entry.Section
				location.Offset = entry.Offset
				location.PageStart = entry.PageStart
				location.PageEnd = entry.PageEnd
				break
			}
		}
	}
	return location
}

func readSection(store *knowledge.Store, docSlug, chunkID string) (string, error) {
	index, err := store.ReadChunksIndex(docSlug)
	if err != nil {
		// Index corrupt — try plain chunk read as fallback.
		if text, chunkErr := store.ReadChunk(docSlug, chunkID); chunkErr == nil {
			return text, nil
		}
		return "", fmt.Errorf("index corrupted for document %q and chunk read also failed: %w", docSlug, err)
	}
	if index == nil {
		// ChunksIndex missing — try plain chunk read as fallback.
		if text, chunkErr := store.ReadChunk(docSlug, chunkID); chunkErr == nil {
			return text, nil
		}
		return "", fmt.Errorf(
			"chunks-index and chunk both missing for document %q chunk %q — "+
				"the document may have been deleted or is not fully indexed; "+
				"try re-searching to get fresh results",
			docSlug, chunkID,
		)
	}
	for _, entry := range index.Chunks {
		if entry.ID == chunkID && entry.SectionChunkID != "" {
			return store.ReadSectionChunk(docSlug, entry.SectionChunkID)
		}
	}
	return store.ReadChunk(docSlug, chunkID)
}

// tryReadChunk reads a chunk from a specific KB, or searches across all KBs
// when kbName is empty.
func tryReadChunk(store *knowledge.Store, kbName, docSlug, chunkID string, ctxCount int) (string, error) {
	if kbName != "" {
		return store.WithKB(kbName).ReadChunkContext(docSlug, chunkID, ctxCount)
	}
	kbs, err := store.ListKBs()
	if err != nil {
		return "", err
	}
	var lastErr error
	for _, kb := range kbs {
		text, err := store.WithKB(kb).ReadChunkContext(docSlug, chunkID, ctxCount)
		if err == nil {
			return text, nil
		}
		lastErr = err
	}
	if lastErr != nil {
		return "", fmt.Errorf("chunk %q not found in document %q across %d KBs: %w — the document may have been deleted or re-indexed; try re-searching", chunkID, docSlug, len(kbs), lastErr)
	}
	return "", fmt.Errorf("document %q not found in any of %d KBs — try re-searching to get current results", docSlug, len(kbs))
}

// tryReadSection reads a section chunk from a specific KB, or searches across
// all KBs when kbName is empty.
func tryReadSection(store *knowledge.Store, kbName, docSlug, chunkID string) (string, error) {
	if kbName != "" {
		return readSection(store.WithKB(kbName), docSlug, chunkID)
	}
	kbs, err := store.ListKBs()
	if err != nil {
		return "", err
	}
	var lastErr error
	for _, kb := range kbs {
		text, err := readSection(store.WithKB(kb), docSlug, chunkID)
		if err == nil {
			return text, nil
		}
		lastErr = err
	}
	if lastErr != nil {
		return "", fmt.Errorf("section read failed for document %q across %d KBs: %w — try reading at chunk level or re-searching", docSlug, len(kbs), lastErr)
	}
	return "", fmt.Errorf("document %q not found in any of %d KBs — try re-searching to get current results", docSlug, len(kbs))
}

// buildEvidenceJSON constructs an EvidenceChunk JSON string that wraps the
// content with full source attribution so the LLM never loses context.
//
// Provenance (document id, location, citation_id, source_confidence) is filled
// from stored metadata. answer_relevance and completeness are always
// "unknown": they depend on the question, which this function does not receive,
// so any text-structure-based guess would be a false claim. The agent must
// judge them from the returned content, and the search score is only a rank
// signal rather than a truth or confidence score.
func buildEvidenceJSON(store *knowledge.Store, kbName, docSlug, chunkID, text string) (string, error) {
	// Resolve the correct store view.
	s := store
	if kbName != "" {
		s = store.WithKB(kbName)
	} else {
		// Try to find the document across all KBs to get metadata.
		kbs, err := store.ListKBs()
		if err == nil {
			for _, kb := range kbs {
				if _, metaErr := store.WithKB(kb).ReadMeta(docSlug); metaErr == nil {
					s = store.WithKB(kb)
					break
				}
			}
		}
	}

	meta, metaErr := s.ReadMeta(docSlug)
	if metaErr != nil {
		// Degrade gracefully: return content without metadata.
		data, _ := json.MarshalIndent(knowledge.EvidenceChunk{
			KBName:     kbName,
			Document:   knowledge.DocumentInfo{ID: docSlug},
			Location:   knowledge.LocationInfo{ChunkID: chunkID},
			Content:    text,
			CitationID: fmt.Sprintf("%s_%s", docSlug, chunkID),
			Evidence: knowledge.EvidenceMeta{
				SourceConfidence: "exact_section",
				AnswerRelevance:  evidenceUnknown,
				Completeness:     evidenceUnknown,
			},
		}, "", "  ")
		return string(data), nil
	}

	evidence := knowledge.EvidenceChunk{
		KBName: kbName,
		Document: knowledge.DocumentInfo{
			ID:           meta.Slug,
			Title:        meta.Title,
			OriginalName: meta.OriginalName,
			Type:         meta.SourceType,
		},
		Location:   passageLocation(s, docSlug, chunkID),
		Content:    text,
		CitationID: fmt.Sprintf("%s_%s", docSlug, chunkID),
	}

	// Evidence quality signals. The read path can establish *location*
	// provenance (source_confidence=exact_section), but it cannot determine
	// whether the passage actually answers the caller's question or is
	// complete without knowing that question. Answer relevance and
	// completeness are therefore reported as "unknown" and left for the agent
	// to judge; the search score is only a rank signal, not a truth score.
	evidence.Evidence = knowledge.EvidenceMeta{
		SourceConfidence: "exact_section", // read path always targets an exact section/chunk
		AnswerRelevance:  evidenceUnknown,
		Completeness:     evidenceUnknown,
	}

	data, err := json.MarshalIndent(evidence, "", "  ")
	if err != nil {
		return "", err
	}
	return string(data), nil
}
