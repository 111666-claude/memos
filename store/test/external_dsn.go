package test

import (
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"sync/atomic"
	"testing"

	_ "github.com/lib/pq" // Register the lib/pq driver used to provision the scratch Postgres database.
)

// externalDBCounter gives each external-DSN test run a unique database name
// within the process; the PID keeps names unique across separate go test
// invocations against the same scratch server.
var externalDBCounter atomic.Uint64

// externalTestDSN provisions an isolated database on an externally provided
// server pointed to by MEMOS_TEST_DSN. The base DSN must connect to a
// maintenance database (for PostgreSQL, usually "postgres") with CREATE
// DATABASE permission. It is a local verification aid; CI uses Testcontainers.
func externalTestDSN(t *testing.T, baseDSN, driver string) string {
	t.Helper()
	switch driver {
	case "postgres":
		return externalPostgresDSN(t, baseDSN)
	default:
		t.Fatalf("MEMOS_TEST_DSN is only supported for the postgres driver, got %q", driver)
		return ""
	}
}

func externalPostgresDSN(t *testing.T, baseDSN string) string {
	t.Helper()
	parsed, err := url.Parse(baseDSN)
	if err != nil {
		t.Fatalf("invalid MEMOS_TEST_DSN %q: %v", baseDSN, err)
	}
	dbName := fmt.Sprintf("memos_ext_%d_%d", os.Getpid(), externalDBCounter.Add(1))

	db, err := sql.Open("postgres", baseDSN)
	if err != nil {
		t.Fatalf("failed to open external postgres DSN: %v", err)
	}
	defer db.Close()
	if _, err := db.Exec("CREATE DATABASE " + dbName); err != nil {
		t.Fatalf("failed to create isolated database %s: %v", dbName, err)
	}

	parsed.Path = "/" + dbName
	return parsed.String()
}
