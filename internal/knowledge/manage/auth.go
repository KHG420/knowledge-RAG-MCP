package manage

import (
	"crypto/subtle"
	"net/http"
	"net/url"
	"strings"

	"knowledge-mcp/internal/knowledge"
)

// managementAuth keeps Bearer authentication for clients while allowing browsers
// to authenticate on the deployment's explicitly configured HTTPS origin.
func managementAuth(apiToken, publicOrigin string, next http.Handler) http.Handler {
	bearer := knowledge.AuthMiddleware(apiToken)(next)
	origin, err := url.Parse(publicOrigin)
	if err != nil || origin.Scheme != "https" || origin.Host == "" ||
		origin.User != nil || origin.Path != "" || origin.String() != "https://"+origin.Host {
		return bearer
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.EqualFold(r.Host, origin.Host) {
			bearer.ServeHTTP(w, r)
			return
		}

		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("X-Content-Type-Options", "nosniff")

		if user, password, ok := r.BasicAuth(); ok && user == "admin" &&
			subtle.ConstantTimeCompare([]byte(password), []byte(apiToken)) == 1 {
			if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Header.Get("Origin") != publicOrigin {
				http.Error(w, "same-origin request required", http.StatusForbidden)
				return
			}
			next.ServeHTTP(w, r)
			return
		}

		if r.Method == http.MethodGet && r.URL.Path == "/" && !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
			w.Header().Set("WWW-Authenticate", `Basic realm="Knowledge RAG Management", charset="UTF-8"`)
		}
		bearer.ServeHTTP(w, r)
	})
}
