package config

import (
	"strings"
	"testing"
	"time"
)

func TestLoadDefaults(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://u:p@localhost:5432/db?sslmode=disable")

	cfg, err := Load(RoleAPI)
	if err != nil {
		t.Fatalf("Load(RoleAPI) error = %v", err)
	}

	if cfg.HTTP.Addr() != "0.0.0.0:8080" {
		t.Errorf("Addr() = %q, want 0.0.0.0:8080", cfg.HTTP.Addr())
	}
	if cfg.HTTP.ShutdownTimeout != 15*time.Second {
		t.Errorf("ShutdownTimeout = %v, want 15s", cfg.HTTP.ShutdownTimeout)
	}
	if cfg.IsProduction() {
		t.Error("IsProduction() = true, want false for the development default")
	}
}

func TestLoadComposesDSNFromPostgresVars(t *testing.T) {
	t.Setenv("POSTGRES_HOST", "db")
	t.Setenv("POSTGRES_USER", "app")
	t.Setenv("POSTGRES_PASSWORD", "secret")
	t.Setenv("POSTGRES_DB", "experiment")

	cfg, err := Load(RoleAPI)
	if err != nil {
		t.Fatalf("Load(RoleAPI) error = %v", err)
	}

	want := "postgres://app:secret@db:5432/experiment?sslmode=disable"
	if cfg.DB.DSN != want {
		t.Errorf("DSN = %q, want %q", cfg.DB.DSN, want)
	}
}

func TestLoadValidationErrors(t *testing.T) {
	tests := []struct {
		name    string
		env     map[string]string
		wantErr string
	}{
		{
			name:    "missing dsn",
			env:     map[string]string{},
			wantErr: "DATABASE_URL",
		},
		{
			name:    "port out of range",
			env:     map[string]string{"DATABASE_URL": "postgres://localhost/db", "HTTP_PORT": "99999"},
			wantErr: "HTTP_PORT",
		},
		{
			name: "min conns above max",
			env: map[string]string{
				"DATABASE_URL":  "postgres://localhost/db",
				"DB_MIN_CONNS":  "20",
				"DB_MAX_CONNS":  "5",
				"POSTGRES_HOST": "",
			},
			wantErr: "DB_MIN_CONNS",
		},
		{
			name:    "bad log format",
			env:     map[string]string{"DATABASE_URL": "postgres://localhost/db", "LOG_FORMAT": "yaml"},
			wantErr: "LOG_FORMAT",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Clear inherited values so each case starts from a known state.
			for _, k := range []string{"DATABASE_URL", "POSTGRES_HOST", "HTTP_PORT", "LOG_FORMAT", "DB_MIN_CONNS", "DB_MAX_CONNS"} {
				t.Setenv(k, "")
			}
			for k, v := range tc.env {
				t.Setenv(k, v)
			}

			_, err := Load(RoleAPI)
			if err == nil {
				t.Fatalf("Load(RoleAPI) error = nil, want error containing %q", tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("error = %v, want it to mention %q", err, tc.wantErr)
			}
		})
	}
}

// clearDatabase removes every way a DSN can be composed so the developer's own
// database configuration cannot leak into a test.
func clearDatabase(t *testing.T) {
	t.Helper()
	t.Setenv("DATABASE_URL", "")
	t.Setenv("POSTGRES_HOST", "")
}

func setIngestEnv(t *testing.T) {
	t.Helper()
	t.Setenv("PUBSUB_SUBSCRIPTION", "consumption-pull")
	t.Setenv("BQ_DATASET", "energy")
	t.Setenv("QUARANTINE_BUCKET", "experiment-go-quarantine")
	t.Setenv("BQ_TABLE", "")
	t.Setenv("INGEST_BATCH_ROWS", "")
	t.Setenv("INGEST_MAX_OUTSTANDING", "")
}

func TestLoadAPIRequiresDatabase(t *testing.T) {
	clearDatabase(t)

	_, err := Load(RoleAPI)
	if err == nil {
		t.Fatal("expected the API role to fail fast without a database")
	}
	if !strings.Contains(err.Error(), "DATABASE_URL") {
		t.Errorf("error = %v, want it to mention DATABASE_URL", err)
	}
}

func TestLoadAPIIgnoresIngestSettings(t *testing.T) {
	clearDatabase(t)
	t.Setenv("DATABASE_URL", "postgres://u:p@localhost:5432/db")
	t.Setenv("PUBSUB_SUBSCRIPTION", "")
	t.Setenv("BQ_DATASET", "")
	t.Setenv("QUARANTINE_BUCKET", "")

	if _, err := Load(RoleAPI); err != nil {
		t.Fatalf("Load(RoleAPI): %v", err)
	}
}

func TestLoadIngestWithoutDatabase(t *testing.T) {
	clearDatabase(t)
	setIngestEnv(t)

	cfg, err := Load(RoleIngest)
	if err != nil {
		t.Fatalf("Load(RoleIngest): %v", err)
	}
	if cfg.DB.DSN != "" {
		t.Errorf("DSN: got %q, want empty", cfg.DB.DSN)
	}
	if cfg.Ingest.BQTable != "readings" {
		t.Errorf("BQTable: got %q, want readings", cfg.Ingest.BQTable)
	}
	if cfg.Ingest.BatchRows != 5000 {
		t.Errorf("BatchRows: got %d, want 5000", cfg.Ingest.BatchRows)
	}
	if cfg.Ingest.MaxOutstanding != 1 {
		t.Errorf("MaxOutstanding: got %d, want 1", cfg.Ingest.MaxOutstanding)
	}
}

func TestLoadIngestRequiresItsSettings(t *testing.T) {
	for _, key := range []string{"PUBSUB_SUBSCRIPTION", "BQ_DATASET", "QUARANTINE_BUCKET"} {
		t.Run(key, func(t *testing.T) {
			clearDatabase(t)
			setIngestEnv(t)
			t.Setenv(key, "")

			_, err := Load(RoleIngest)
			if err == nil {
				t.Fatalf("Load(RoleIngest) error = nil, want error naming %s", key)
			}
			if !strings.Contains(err.Error(), key) {
				t.Errorf("error = %v, want it to mention %s", err, key)
			}
		})
	}
}

func TestLoadIngestRejectsNonPositive(t *testing.T) {
	for _, key := range []string{"INGEST_BATCH_ROWS", "INGEST_MAX_OUTSTANDING"} {
		t.Run(key, func(t *testing.T) {
			clearDatabase(t)
			setIngestEnv(t)
			t.Setenv(key, "0")

			_, err := Load(RoleIngest)
			if err == nil {
				t.Fatalf("Load(RoleIngest) error = nil, want error naming %s", key)
			}
			if !strings.Contains(err.Error(), key) {
				t.Errorf("error = %v, want it to mention %s", err, key)
			}
		})
	}
}
