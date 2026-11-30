package httpserver

import (
	"context"
	"log/slog"
	"net/http"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/go-chi/chi/v5"

	"github.com/rezify-labs/rezify/internal/api"
	"github.com/rezify-labs/rezify/openapi"
)

// The contract and the router must list exactly the same operations, so the
// published API never drifts from what the server really serves.
func TestRoutesMatchOpenAPI(t *testing.T) {
	doc, err := openapi3.NewLoader().LoadFromData(openapi.Spec)
	if err != nil {
		t.Fatalf("load spec: %v", err)
	}
	if err := doc.Validate(context.Background()); err != nil {
		t.Fatalf("invalid spec: %v", err)
	}
	inSpec := map[string]bool{}
	for path, item := range doc.Paths.Map() {
		for method := range item.Operations() {
			inSpec[method+" "+path] = true
		}
	}
	inRouter := map[string]bool{}
	walk := func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		if method != http.MethodOptions { // CORS preflights are not operations
			inRouter[method+" "+route] = true
		}
		return nil
	}
	if err := chi.Walk(NewRouter(Options{
		Logger: slog.New(slog.DiscardHandler), Stream: http.NotFoundHandler(), StreamPath: api.InboxStreamPath,
	}), walk); err != nil {
		t.Fatal(err)
	}
	for op := range inRouter {
		if !inSpec[op] {
			t.Errorf("route %s is served but missing from openapi/rezify.yaml", op)
		}
	}
	for op := range inSpec {
		if !inRouter[op] {
			t.Errorf("operation %s is in openapi/rezify.yaml but not served", op)
		}
	}
}
