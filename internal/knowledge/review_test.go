package knowledge

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestReleaseFollowsExactRevision(t *testing.T) {
	db := NewMockBackend()
	if err := db.CreateKB(ClaimLibrary, ""); err != nil {
		t.Fatal(err)
	}
	if err := db.CreateKB("other", ""); err != nil {
		t.Fatal(err)
	}
	s := NewStoreWithBackendAt(db, t.TempDir()).WithKB(ClaimLibrary)
	const slug = "claim-topic-demo"
	if err := db.WriteMeta(ClaimLibrary, slug, &DocumentMeta{Slug: slug, OriginalName: "demo.txt"}); err != nil {
		t.Fatal(err)
	}
	if err := db.WriteChunk(ClaimLibrary, slug, "001", "sample"); err != nil {
		t.Fatal(err)
	}
	set := func(version string) {
		if err := db.WriteChunksIndex(ClaimLibrary, slug, &ChunksIndex{Slug: slug, Checksum: version}); err != nil {
			t.Fatal(err)
		}
	}
	set("v1")
	read := func(allowed bool) {
		t.Helper()
		_, _, _, err := s.ResearchPassage(context.Background(), slug, "001", 100)
		if (err == nil) != allowed {
			t.Fatalf("allowed=%v err=%v", allowed, err)
		}
	}
	read(false)
	r, err := s.CurrentReview(slug)
	if err != nil {
		t.Fatal(err)
	}
	r.Kind = "topic"
	r.Status = "approved"
	saved, err := s.SaveReview(slug, r)
	if err != nil {
		t.Fatal(err)
	}
	read(true)
	if _, err = s.SaveReview(slug, r); !errors.Is(err, ErrReviewChanged) {
		t.Fatal("stale revision accepted")
	}
	end := time.Now().UTC().Add(time.Hour)
	saved.ExpiresAt = &end
	if saved.Usable(end) || !saved.Usable(end.Add(-time.Second)) {
		t.Fatal("expiry must be exclusive")
	}
	saved.Scope = "internal"
	saved, err = s.SaveReview(slug, saved)
	if err != nil {
		t.Fatal(err)
	}
	read(false)
	saved.Scope = "library"
	saved, err = s.SaveReview(slug, saved)
	if err != nil {
		t.Fatal(err)
	}
	set("v2")
	read(false)
	if _, err = s.SaveReview(slug, saved); !errors.Is(err, ErrReviewChanged) {
		t.Fatal("stale body accepted")
	}
	next, err := s.CurrentReview(slug)
	if err != nil || next.Status != "pending" || next.Version != "v2" {
		t.Fatal(next, err)
	}
	if !s.WithKB("other").CanRetrieve(slug, "v2") {
		t.Fatal("unrelated library changed")
	}
}
