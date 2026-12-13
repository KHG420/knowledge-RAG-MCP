package manage_test

import (
	"encoding/json"
	"knowledge-mcp/internal/knowledge"
	"strings"
	"testing"
)

func TestMaterialReviewAPI(t *testing.T) {
	store, srv, _, slug := newTestStore(t)
	idx, err := store.Backend().ReadChunksIndex("test-kb", slug)
	if err != nil {
		t.Fatal(err)
	}
	idx.Checksum = "version1"
	if err := store.Backend().WriteChunksIndex("test-kb", slug, idx); err != nil {
		t.Fatal(err)
	}
	path := "/api/documents/" + slug + "/review?kb=test-kb"
	var r knowledge.Review
	if err := json.Unmarshal([]byte(mustGetBody(t, doRequest(srv, "GET", path, nil), 200)), &r); err != nil {
		t.Fatal(err)
	}
	if r.Version != "version1" || r.Status != "unmanaged" {
		t.Fatal(r)
	}
	r.Status = "pending"
	b, _ := json.Marshal(r)
	mustGetBody(t, doRequest(srv, "PUT", path, strings.NewReader(string(b))), 200)
	mustGetBody(t, doRequest(srv, "PUT", path, strings.NewReader(string(b))), 409)
	if store.CanRetrieve(slug, "version1") {
		t.Fatal("pending material reached retrieval")
	}
	mustGetBody(t, doRequest(srv, "PUT", path, strings.NewReader("{}")), 400)
}
