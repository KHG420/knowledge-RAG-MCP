package knowledge

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const ClaimLibrary = "claim-replies"

var (
	ErrNotReleased   = errors.New("material is not available for retrieval")
	ErrReviewChanged = errors.New("material or approval changed")
	ErrInvalidReview = errors.New("invalid review settings")
	reviewWrite      sync.Mutex
)

// Review is bound to the indexed checksum, independent of file names, tags and vector caches.
type Review struct {
	Version   string     `json:"version"`
	Revision  int        `json:"revision"`
	Kind      string     `json:"kind"`
	Scope     string     `json:"scope"`
	Status    string     `json:"status"`
	ExpiresAt *time.Time `json:"expiresAt"`
	UpdatedAt *time.Time `json:"updatedAt,omitempty"`
}

func (r Review) valid() bool {
	return r.Version != "" && r.Revision >= 0 &&
		(r.Kind == "topic" || r.Kind == "case" || r.Kind == "template" || r.Kind == "reference") &&
		(r.Scope == "library" || r.Scope == "internal") &&
		(r.Status == "pending" || r.Status == "approved" || r.Status == "rejected" || r.Status == "retired")
}
func (r Review) Usable(now time.Time) bool {
	return r.valid() && r.Status == "approved" && r.Scope == "library" && (r.ExpiresAt == nil || now.Before(*r.ExpiresAt))
}
func (s *Store) reviewPath(slug string) string {
	key := sha256.Sum256([]byte(s.kbName + "\x00" + slug))
	return filepath.Join(s.dataDir, ".reviews", fmt.Sprintf("%x.json", key))
}

func (s *Store) ReviewFor(slug, version string) (Review, error) {
	current := Review{Version: version, Kind: "reference", Scope: "library", Status: "pending"}
	if s.kbName == ClaimLibrary && strings.HasPrefix(slug, "claim-reply-") && strings.Contains(slug, "-feedback-") {
		current.Kind = "case"
	}
	f, err := os.Open(s.reviewPath(slug))
	if errors.Is(err, os.ErrNotExist) {
		// Other existing libraries keep their ordinary visibility until explicitly governed.
		if s.kbName != ClaimLibrary {
			current.Status = "unmanaged"
		}
		return current, nil
	}
	if err != nil {
		return Review{}, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 4097))
	var old Review
	if err != nil || len(b) > 4096 || json.Unmarshal(b, &old) != nil || !old.valid() || old.Revision == 0 {
		return Review{}, ErrInvalidReview
	}
	if old.Version == version {
		return old, nil
	}
	current.Revision = old.Revision
	current.Kind = old.Kind
	current.Scope = old.Scope
	return current, nil
}

func (s *Store) CanRetrieve(slug, version string) bool {
	r, err := s.ReviewFor(slug, version)
	return err == nil && (r.Status == "unmanaged" || r.Usable(time.Now()))
}

// CurrentReview deliberately bypasses Redis to avoid approving a replaced file.
func (s *Store) CurrentReview(slug string) (Review, error) {
	if s.kbName == "" || s.ValidateComponent(slug) != nil || s.IsTombstoned(slug) {
		return Review{}, ErrPassageUnavailable
	}
	idx, err := s.backend.ReadChunksIndex(s.kbName, slug)
	if err != nil || idx == nil || idx.Checksum == "" {
		return Review{}, ErrPassageUnavailable
	}
	return s.ReviewFor(slug, idx.Checksum)
}

func (s *Store) SaveReview(slug string, next Review) (Review, error) {
	if !next.valid() {
		return Review{}, ErrInvalidReview
	}
	if !reviewWrite.TryLock() {
		return Review{}, ErrReviewChanged
	}
	defer reviewWrite.Unlock()
	old, err := s.CurrentReview(slug)
	if err != nil {
		return Review{}, err
	}
	if old.Version != next.Version || old.Revision != next.Revision {
		return Review{}, ErrReviewChanged
	}
	now := time.Now().UTC()
	if next.Status == "approved" && next.ExpiresAt != nil && !next.ExpiresAt.After(now) {
		return Review{}, ErrInvalidReview
	}
	next.UpdatedAt = &now
	next.Revision++
	path := s.reviewPath(slug)
	if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return Review{}, err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".pending-*")
	if err != nil {
		return Review{}, err
	}
	defer os.Remove(tmp.Name())
	err = json.NewEncoder(tmp).Encode(next)
	if err == nil {
		err = tmp.Sync()
	}
	closeErr := tmp.Close()
	if err != nil {
		return Review{}, err
	}
	if closeErr != nil {
		return Review{}, closeErr
	}
	if err = os.Rename(tmp.Name(), path); err != nil {
		return Review{}, err
	}
	return next, nil
}
