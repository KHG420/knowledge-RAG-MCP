package knowledge

import (
	"context"
	"encoding/json"
	"net/http"
	"time"
)

// BuildRevision can be set by the release build.
var BuildRevision = "development"

// Health reports readiness for both the management and MCP listeners.
func Health(w http.ResponseWriter, r *http.Request, backend StorageBackend) {
	status := http.StatusOK
	result := map[string]any{"status": "ok", "version": "1.0.0", "revision": BuildRevision}
	if db, ok := backend.(interface{ Health(context.Context) error }); ok {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := db.Health(ctx); err != nil {
			status = http.StatusServiceUnavailable
			result["status"] = "degraded"
			result["mysql"] = map[string]string{"status": "unhealthy"}
		} else {
			result["mysql"] = map[string]string{"status": "healthy"}
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(result)
}
