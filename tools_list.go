package main

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	"knowledge-mcp/internal/knowledge"
	"knowledge-mcp/internal/logging"
)

func registerListKBs(s *server.MCPServer, store *knowledge.Store, logger *logging.Logger) {
	tool := mcp.NewTool("knowledge_list_kbs",
		mcp.WithDescription(store.ToolListKBsDesc()),
	)

	s.AddTool(tool, func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		kbs, err := store.ListKBsInfo()
		if err != nil {
			return mcp.NewToolResultError(fmt.Sprintf("list KBs failed: %v", err)), nil
		}
		type kbEntry struct {
			Name        string `json:"name"`
			Description string `json:"description"`
		}
		entries := make([]kbEntry, 0, len(kbs))
		scope := knowledge.ReaderLibraries(ctx)
		for _, kb := range kbs {
			if scope != nil && !slices.Contains(scope, kb.Name) {
				continue
			}
			desc := kb.Description
			if desc == "" {
				desc = "(no description)"
			}
			entries = append(entries, kbEntry{Name: kb.Name, Description: desc})
		}
		result := map[string]any{
			"count":          len(entries),
			"knowledgeBases": entries,
		}
		data, _ := json.MarshalIndent(result, "", "  ")
		logger.WithModule("tool").Debugf("knowledge_list_kbs: count=%d", len(entries))
		return mcp.NewToolResultText(string(data)), nil
	})
}

func registerList(s *server.MCPServer, store *knowledge.Store, logger *logging.Logger) {
	tool := mcp.NewTool("knowledge_list",
		mcp.WithDescription(store.ToolListDesc()),
		mcp.WithString("kbName",
			mcp.Description("Optional knowledge base name. When set, list only documents in that KB. When omitted, list all KBs."),
		),
	)

	s.AddTool(tool, func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		kbName := getString(req, "kbName")
		var full []knowledge.DocumentMeta
		var err error
		if kbName != "" {
			full, err = store.WithKB(kbName).ListDocuments()
		} else {
			full, err = store.ListDocumentsAll()
		}
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		// Document titles and abstracts are also evidence. Never list a withdrawn version.
		views := map[string]*knowledge.Store{}
		full = slices.DeleteFunc(full, func(doc knowledge.DocumentMeta) bool {
			kb := kbName
			if kb == "" && len(doc.Tags) > 0 {
				kb, _ = strings.CutPrefix(doc.Tags[len(doc.Tags)-1], "kb:")
			}
			if kb == "" || ctx.Err() != nil {
				return true
			}
			v := views[kb]
			if v == nil {
				v = store.WithKB(kb)
				views[kb] = v
			}
			if v.KBName() != kb {
				return true
			}
			if r, err := v.ReviewFor(doc.Slug, ""); err == nil && r.Status == "unmanaged" {
				return false
			}
			r, err := v.CurrentReview(doc.Slug)
			return err != nil || !r.Usable(time.Now())
		})
		if len(full) == 0 {
			return mcp.NewToolResultText("Knowledge base is empty."), nil
		}

		// Cap display at 10 documents.
		display := full
		if len(display) > 10 {
			display = display[:10]
		}
		logger.WithModule("tool").Debugf("knowledge_list: kb=%q total=%d displayed=%d", kbName, len(full), len(display))

		var msg string
		if len(full) > 10 {
			msg = fmt.Sprintf("Showing %d of %d documents.\n\n", len(display), len(full))
		}

		data, _ := json.MarshalIndent(display, "", "  ")
		return mcp.NewToolResultText(msg + string(data)), nil
	})
}
