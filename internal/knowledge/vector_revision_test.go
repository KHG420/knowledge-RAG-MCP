package knowledge

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

type revisionEmbedder struct {
	*MockEmbedder
	revision string
}

func (e revisionEmbedder) EmbeddingIdentity() string { return e.revision }

func TestSameDimensionModelChangeRequiresNewVectors(t *testing.T) {
	store := NewStoreWithBackendAt(NewMockBackend(), t.TempDir())
	if err := store.CreateKB("claims", "approved claim wording"); err != nil {
		t.Fatal(err)
	}
	store = store.WithKB("claims")
	store.SetEmbedder(revisionEmbedder{NewMockEmbedder(4), "revision-a"})
	path := filepath.Join(t.TempDir(), "reply.md")
	if err := os.WriteFile(path, []byte("A reply explains the relevant contractual weather criterion."), 0o600); err != nil {
		t.Fatal(err)
	}
	doc, err := store.UploadDocument(path)
	if err != nil {
		t.Fatal(err)
	}
	store.SetEmbedder(revisionEmbedder{NewMockEmbedder(4), "revision-b"})
	if old, err := store.loadVectorIndex(); err != nil || old != nil {
		t.Fatalf("old model graph was reused: %v", err)
	}
	result, err := store.ReEmbedMissingVectors(context.Background(), doc.Slug, nil)
	if err != nil || result.ChunksEmbedded == 0 {
		t.Fatalf("same-dimension model change failed to re-embed: %+v %v", result, err)
	}
	index, err := store.ReadChunksIndex(doc.Slug)
	if err != nil || index.EmbeddingID != "revision-b" {
		t.Fatalf("index has incorrect embedding identity: %+v %v", index, err)
	}
	if current, err := store.loadVectorIndex(); err != nil || !current.SupportsEmbedder(store.Embedder()) {
		t.Fatalf("new model graph was not persisted: %v", err)
	}
}
