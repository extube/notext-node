// Package swagger serves interactive API documentation under
// /swagger-api:
//
//	GET /swagger-api/            — Swagger UI (loads the spec below)
//	GET /swagger-api/openapi.json — the OpenAPI 3.0 spec of this service
//
// The spec and the UI page are embedded in the binary (go:embed). The
// Swagger UI assets themselves load from a CDN; the spec is always
// served locally, so tooling can consume it without the UI.
package swagger

import (
	"embed"
	"net/http"
)

//go:embed openapi.json ui.html
var assets embed.FS

// NewHandler returns an http.Handler for the /swagger-api subtree. It
// expects paths with the /swagger-api prefix already stripped.
func NewHandler() http.Handler {
	spec, err := assets.ReadFile("openapi.json")
	if err != nil {
		panic("swagger: embedded openapi.json: " + err.Error())
	}
	ui, err := assets.ReadFile("ui.html")
	if err != nil {
		panic("swagger: embedded ui.html: " + err.Error())
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(ui)
	})
	mux.HandleFunc("GET /openapi.json", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(spec)
	})
	return mux
}
