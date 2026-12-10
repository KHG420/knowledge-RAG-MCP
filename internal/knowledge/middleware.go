package knowledge

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"net/http"
	"strings"

	"knowledge-mcp/internal/config"
)

// CORSMiddleware wraps an http.Handler with permissive CORS headers suitable
// for a local management UI. In production, restrict origins as needed.
func CORSMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, X-Requested-With")
		w.Header().Set("Access-Control-Max-Age", "86400")

		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}

		next.ServeHTTP(w, r)
	})
}

type libraryScopeKey struct{}

// ReaderLibraries returns the authorized libraries for a scoped MCP request.
// A nil scope belongs to the legacy local/stdio tools.
func ReaderLibraries(ctx context.Context) []string {
	libraries, _ := ctx.Value(libraryScopeKey{}).([]string)
	return libraries
}

func ReaderAuthMiddleware(grants []config.ReaderGrant, next http.Handler) http.Handler {
	type grant struct {
		hash      [sha256.Size]byte
		libraries []string
	}
	compiled := make([]grant, 0, len(grants))
	for _, raw := range grants {
		digest, err := hex.DecodeString(raw.TokenSHA256)
		if err == nil && len(digest) == sha256.Size && len(raw.KnowledgeBases) > 0 {
			compiled = append(compiled, grant{hash: [sha256.Size]byte(digest), libraries: raw.KnowledgeBases})
		}
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			next.ServeHTTP(w, r)
			return
		}
		token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if ok && token != "" {
			digest := sha256.Sum256([]byte(token))
			for _, allowed := range compiled {
				if subtle.ConstantTimeCompare(digest[:], allowed.hash[:]) == 1 {
					ctx := context.WithValue(r.Context(), libraryScopeKey{}, allowed.libraries)
					next.ServeHTTP(w, r.WithContext(ctx))
					return
				}
			}
		}
		w.Header().Set("WWW-Authenticate", "Bearer")
		http.Error(w, "authentication required", http.StatusUnauthorized)
	})
}

// AuthMiddleware validates a Bearer token against the configured APIToken.
// When APIToken is empty, all requests pass through (auth disabled).
// The health endpoint is always exempt from authentication.
func AuthMiddleware(apiToken string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Always allow health endpoint.
			if r.URL.Path == "/health" || r.URL.Path == "/api/health" {
				next.ServeHTTP(w, r)
				return
			}

			// When no token is configured, auth is disabled.
			if apiToken == "" {
				next.ServeHTTP(w, r)
				return
			}

			auth := r.Header.Get("Authorization")
			if auth == "" {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusUnauthorized)
				w.Write([]byte(`{"error":"missing Authorization header"}`))
				return
			}

			if !strings.HasPrefix(auth, "Bearer ") {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusUnauthorized)
				w.Write([]byte(`{"error":"missing Authorization header"}`))
				return
			}

			token := strings.TrimPrefix(auth, "Bearer ")
			if subtle.ConstantTimeCompare([]byte(token), []byte(apiToken)) != 1 {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusUnauthorized)
				w.Write([]byte(`{"error":"invalid token"}`))
				return
			}

			next.ServeHTTP(w, r)
		})
	}
}
