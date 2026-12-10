package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	"knowledge-mcp/internal/config"
	"knowledge-mcp/internal/knowledge"
	"knowledge-mcp/internal/logging"
)

const initializeBody = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{},"clientInfo":{"name":"test","version":"1.0"}}}`

type unreachableBackend struct{ knowledge.StorageBackend }

func (unreachableBackend) Health(context.Context) error {
	return errors.New("private database address")
}

func TestProductionMCPScopeAndReadiness(t *testing.T) {
	store := newTestResearchStore(t)
	for _, kb := range []string{"claims", "finance"} {
		if err := store.CreateKB(kb, kb); err != nil {
			t.Fatal(err)
		}
	}
	srv := server.NewMCPServer("knowledge-mcp", "test", server.WithToolCapabilities(true))
	registerAllTools(srv, store, logging.NewNopLogger())
	const reader = "contract-reader-fixture"
	cfg := &config.Config{
		Production: true, APIToken: "admin-fixture",
		Readers: []config.ReaderGrant{{
			TokenSHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(reader))), KnowledgeBases: []string{"claims"},
		}},
	}
	h, _ := newMCPHandler(cfg, srv, logging.NewNopLogger(), unreachableBackend{})
	if rec := doRequest(h, http.MethodPost, "/mcp", initializeBody, cfg.APIToken); rec.Code != http.StatusUnauthorized {
		t.Fatalf("reader endpoint accepted an administration credential: %d", rec.Code)
	}
	catalog := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"knowledge_list_kbs","arguments":{}}}`
	rec := doRequest(h, http.MethodPost, "/mcp", catalog, reader)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "claims") || strings.Contains(rec.Body.String(), "finance") {
		t.Fatalf("catalog did not respect library scope: %s", rec.Body.String())
	}
	for _, call := range []string{
		`{"name":"knowledge_research","arguments":{"question":"contract","kbName":"finance"}}`,
		`{"name":"knowledge_read","arguments":{"docSlug":"letter","chunkID":"000","kbName":"finance"}}`,
	} {
		request := `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":` + call + "}"
		rec = doRequest(h, http.MethodPost, "/mcp", request, reader)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "authorized for this credential") {
			t.Fatalf("tool did not reject a library outside the scope: %s", rec.Body.String())
		}
	}
	rec = doRequest(h, http.MethodGet, "/health", "", "")
	if rec.Code != http.StatusServiceUnavailable || strings.Contains(rec.Body.String(), "private database address") {
		t.Fatalf("readiness check returned %d %s", rec.Code, rec.Body.String())
	}
}

func newTestMCPHandler(t *testing.T, apiToken string) http.Handler {
	t.Helper()
	s := server.NewMCPServer("knowledge-mcp", "test", server.WithToolCapabilities(true))
	cfg := &config.Config{APIToken: apiToken}
	handler, _ := newMCPHandler(cfg, s, logging.NewNopLogger())
	return handler
}

func doRequest(h http.Handler, method, path, body, bearer string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// TestMCPAuth_TokenProtectsTransports verifies the existing api_token now
// guards /mcp, /sse and /message on the real routed handler.
func TestMCPAuth_TokenProtectsTransports(t *testing.T) {
	h := newTestMCPHandler(t, "secret-token")

	for _, path := range []string{"/mcp", "/sse", "/message"} {
		if rec := doRequest(h, http.MethodPost, path, initializeBody, ""); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s without bearer: got %d, want 401", path, rec.Code)
		}
		if rec := doRequest(h, http.MethodPost, path, initializeBody, "wrong-token"); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s with wrong bearer: got %d, want 401", path, rec.Code)
		}
	}
}

// TestMCPAuth_CorrectTokenInitializes checks a valid initialize request works
// when the correct bearer token is supplied.
func TestMCPAuth_CorrectTokenInitializes(t *testing.T) {
	h := newTestMCPHandler(t, "secret-token")

	rec := doRequest(h, http.MethodPost, "/mcp", initializeBody, "secret-token")
	if rec.Code != http.StatusOK {
		t.Fatalf("initialize with correct token: got %d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "serverInfo") {
		t.Fatalf("expected an initialize result, got: %s", rec.Body.String())
	}
}

// TestMCPAuth_EmptyTokenStaysOpen verifies the current open behavior is
// unchanged when no api_token is configured.
func TestMCPAuth_EmptyTokenStaysOpen(t *testing.T) {
	h := newTestMCPHandler(t, "")

	rec := doRequest(h, http.MethodPost, "/mcp", initializeBody, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("empty token: /mcp without bearer got %d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "serverInfo") {
		t.Fatalf("expected an initialize result, got: %s", rec.Body.String())
	}
}

// TestRegisterAllTools_RegistersExactlyThree pins the agent-facing surface to
// the three tools the docs advertise.
func TestRegisterAllTools_RegistersExactlyThree(t *testing.T) {
	store := newTestResearchStore(t)
	s := server.NewMCPServer("knowledge-mcp", "test", server.WithToolCapabilities(true))
	registerAllTools(s, store, logging.NewNopLogger())

	body := []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	resp, ok := s.HandleMessage(context.Background(), body).(mcp.JSONRPCResponse)
	if !ok {
		t.Fatal("expected JSONRPCResponse for tools/list")
	}
	var tools []mcp.Tool
	switch v := resp.Result.(type) {
	case *mcp.ListToolsResult:
		tools = v.Tools
	case mcp.ListToolsResult:
		tools = v.Tools
	default:
		t.Fatalf("unexpected tools/list result type %T", resp.Result)
	}

	names := make([]string, 0, len(tools))
	for _, tool := range tools {
		names = append(names, tool.Name)
	}
	sort.Strings(names)
	want := []string{"knowledge_list_kbs", "knowledge_read", "knowledge_research"}
	if len(names) != len(want) {
		t.Fatalf("registered tools = %v, want exactly %v", names, want)
	}
	for i := range want {
		if names[i] != want[i] {
			t.Fatalf("registered tools = %v, want %v", names, want)
		}
	}
}
