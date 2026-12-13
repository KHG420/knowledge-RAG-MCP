package manage

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"knowledge-mcp/internal/knowledge"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

var (
	feedbackID   = regexp.MustCompile("^[0-9a-f]{64}$")
	subjectName  = regexp.MustCompile("^[一-龥]{2,16}$")
	enLine       = regexp.MustCompile("^[a-zA-Z ,.'?-]{6,180}$")
	zhLine       = regexp.MustCompile("^[一-龥，。！？、；]{6,180}$")
	feedbackGate sync.Mutex
)

type feedbackEntry struct {
	ID       string `json:"id"`
	Revision int    `json:"revision"`
	Feedback struct {
		Subject   string `json:"subject"`
		Action    string `json:"action"`
		Usage     string `json:"usage"`
		Draft     string `json:"draft"`
		Outcome   string `json:"outcome"`
		English   string `json:"english"`
		Chinese   string `json:"chinese"`
		Sanitized bool   `json:"sanitized"`
	} `json:"feedback"`
}

func (entry feedbackEntry) name() string {
	return "claim-reply-" + strings.ReplaceAll(entry.Feedback.Action, "_", "-")
}

func (entry feedbackEntry) markdown() string {
	f := entry.Feedback
	return fmt.Sprintf("# %s · 已发复盘\n\n**当轮来信** %s争点。\n**当时已发** 经办人已核实已发件，以下为脱敏改写。\n**可借鉴的处理** %s\nReply EN: %s\nReply ZH: %s\n", f.Subject, f.Subject, f.Chinese, f.English, f.Chinese)
}

func readFeedback(dir, id string) (feedbackEntry, error) {
	var entry feedbackEntry
	invalid := errors.New("invalid feedback")
	if !feedbackID.MatchString(id) {
		return entry, invalid
	}
	path := filepath.Join(dir, id+".json")
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 4096 {
		return entry, invalid
	}
	file, err := os.Open(path)
	if err != nil {
		return entry, err
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, 4097))
	if err != nil || len(raw) > 4096 {
		return entry, invalid
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(&entry) != nil || d.Decode(new(any)) != io.EOF || entry.Revision < 1 {
		return entry, invalid
	}
	f := entry.Feedback
	if !f.Sanitized || !enLine.MatchString(f.English) || !zhLine.MatchString(f.Chinese) || !subjectName.MatchString(f.Subject) ||
		strings.Contains(strings.ToLower(f.English), "www") || strings.Contains(f.English, "..") || qualityActions[strings.ReplaceAll(f.Action, "_", "-")] == "" {
		return entry, invalid
	}
	switch f.Usage {
	case "used", "unused", "unknown":
	default:
		return entry, invalid
	}
	switch f.Draft {
	case "adopted", "edited", "unused", "unknown":
	default:
		return entry, invalid
	}
	switch f.Outcome {
	case "unknown", "accepted", "disputed", "closed":
	default:
		return entry, invalid
	}
	entry.ID = id
	return entry, nil
}

// An override applies only to the new pending document. The operator's
// submitted, de-identified feedback and its stable identifier stay untouched.
func (entry *feedbackEntry) confirmSubject(body io.Reader) error {
	buf, err := io.ReadAll(io.LimitReader(body, 257))
	if err != nil || len(buf) > 256 {
		return errors.New("invalid subject")
	}
	if len(buf) == 0 {
		return nil
	}
	var request struct {
		Subject string `json:"subject"`
	}
	decoder := json.NewDecoder(bytes.NewReader(buf))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&request) != nil || decoder.Decode(new(any)) != io.EOF || !subjectName.MatchString(request.Subject) {
		return errors.New("invalid subject")
	}
	entry.Feedback.Subject = request.Subject
	return nil
}

func (srv *Server) handleClaimFeedback(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.URL.Query().Get("kb") != knowledge.ClaimLibrary {
		writeError(w, 400, "invalid library")
		return
	}
	dir := os.Getenv("KNOWLEDGE_CLAIM_FEEDBACK_DIR")
	if dir == "" {
		writeError(w, 503, "feedback unavailable")
		return
	}
	if !feedbackGate.TryLock() {
		writeError(w, 429, "busy")
		return
	}
	defer feedbackGate.Unlock()
	if r.Method == http.MethodPost {
		entry, err := readFeedback(dir, r.PathValue("id"))
		if err != nil {
			writeError(w, 404, "feedback unavailable")
			return
		}
		if entry.confirmSubject(r.Body) != nil {
			writeError(w, 400, "invalid subject")
			return
		}
		release, ok := srv.admitUpload(w)
		if !ok {
			return
		}
		defer release()
		ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
		defer cancel()
		tmp, err := os.MkdirTemp("", "knowledge-feedback-*")
		if err != nil {
			writeError(w, 503, "storage unavailable")
			return
		}
		defer os.RemoveAll(tmp)
		path := filepath.Join(tmp, entry.name()+".md")
		if os.WriteFile(path, []byte(entry.markdown()), 0600) != nil {
			writeError(w, 503, "storage unavailable")
			return
		}
		view := srv.Service().WithKB(knowledge.ClaimLibrary)
		doc, err := view.ImportClaimFeedback(ctx, path, entry.ID)
		if errors.Is(err, knowledge.ErrPublicationConflict) {
			writeError(w, 409, "already submitted")
			return
		}
		if err != nil {
			writeError(w, 503, "import unavailable")
			return
		}
		writeJSON(w, 200, map[string]string{"slug": doc.Slug})
		return
	}
	folder, err := os.Open(dir)
	if err != nil {
		writeError(w, 503, "feedback unavailable")
		return
	}
	defer folder.Close()
	entries, err := folder.ReadDir(514)
	if (err != nil && err != io.EOF) || len(entries) > 513 {
		writeError(w, 503, "feedback unavailable")
		return
	}
	rows := make([]feedbackEntry, 0, len(entries))
	for _, file := range entries {
		if r.Context().Err() != nil {
			return
		}
		if file.Name() == ".feedback-tmp" {
			continue
		}
		key, ok := strings.CutSuffix(file.Name(), ".json")
		if !ok || len(rows) >= 512 {
			writeError(w, 503, "invalid feedback store")
			return
		}
		item, err := readFeedback(dir, key)
		if err != nil {
			writeError(w, 503, "unable to verify feedback")
			return
		}
		rows = append(rows, item)
	}
	writeJSON(w, 200, map[string]any{"rows": rows})
}
