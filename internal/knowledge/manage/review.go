package manage

import (
	"encoding/json"
	"errors"
	"io"
	"knowledge-mcp/internal/knowledge"
	"net/http"
)

func (srv *Server) handleReview(w http.ResponseWriter, r *http.Request) {
	kb, slug := r.URL.Query().Get("kb"), r.PathValue("slug")
	if kb == "" || slug == "" || srv.Service().ValidateComponent(kb) != nil || srv.Service().ValidateComponent(slug) != nil {
		writeError(w, 400, "invalid scope")
		return
	}
	view := srv.Service().WithKB(kb)
	if view.KBName() != kb {
		writeError(w, 400, "invalid library")
		return
	}
	var result knowledge.Review
	var err error
	if r.Method == http.MethodPut {
		var input knowledge.Review
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
		dec.DisallowUnknownFields()
		if dec.Decode(&input) != nil || dec.Decode(new(any)) != io.EOF {
			writeError(w, 400, "invalid review")
			return
		}
		result, err = view.SaveReview(slug, input)
	} else {
		result, err = view.CurrentReview(slug)
	}
	switch {
	case errors.Is(err, knowledge.ErrReviewChanged):
		writeError(w, 409, "refresh the document before reviewing")
	case errors.Is(err, knowledge.ErrInvalidReview):
		writeError(w, 400, "check review settings")
	case errors.Is(err, knowledge.ErrPassageUnavailable):
		writeError(w, 404, "active version unavailable")
	case err != nil:
		writeError(w, 503, "review unavailable")
	default:
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, 200, result)
	}
}
