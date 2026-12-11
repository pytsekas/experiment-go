package httpapi

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestTaskRoutesAbsentWithoutTasksService covers a deployment without a
// database, which leaves Deps.Tasks nil (the ingest binary's health router). The
// /api/v1/tasks group must not be registered in that configuration, since a
// request reaching a handler holding a nil service would panic instead of
// failing cleanly.
func TestTaskRoutesAbsentWithoutTasksService(t *testing.T) {
	t.Parallel()

	r := NewRouter(Deps{
		Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
		Version: "test",
	})

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/tasks", nil))

	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404 when Tasks is nil (body: %s)", rec.Code, rec.Body.String())
	}
}

// TestBurnWorksWithoutTasksService documents the decision that the burn
// endpoint is independent of Tasks: an ingest deployment that opts into the
// CPU-burn diagnostic gets it even though it has no task service at all.
func TestBurnWorksWithoutTasksService(t *testing.T) {
	t.Parallel()

	r := NewRouter(Deps{
		Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
		Version:    "test",
		EnableBurn: true,
	})

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/burn?ms=0", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: burn must not depend on Tasks (body: %s)", rec.Code, rec.Body.String())
	}
}

// TestHealthProbesWorkWithoutTasksService confirms the health/readiness
// endpoints, which do not depend on Tasks, are unaffected by it being nil.
func TestHealthProbesWorkWithoutTasksService(t *testing.T) {
	t.Parallel()

	r := NewRouter(Deps{
		Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
		Version: "test",
	})

	for _, target := range []string{"/healthz", "/readyz"} {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, target, nil))

		if rec.Code != http.StatusOK {
			t.Errorf("%s status = %d, want 200 (body: %s)", target, rec.Code, rec.Body.String())
		}
	}
}
