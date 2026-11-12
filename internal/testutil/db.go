package testutil

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

var dbName = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

// DSN creates a private database if needed and returns its URL.
func DSN(t *testing.T, name string) string {
	t.Helper()
	if !dbName.MatchString(name) {
		t.Fatalf("bad database name %q", name)
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, "postgres://solo:solo@127.0.0.1:5432/solo?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	reader := conn.PgConn().Exec(ctx, "CREATE DATABASE "+name)
	results, err := reader.ReadAll()
	reader.Close()
	if err != nil && !isDuplicateDatabase(err) {
		t.Fatal(err)
	}
	for _, res := range results {
		if res.Err == nil {
			continue
		}
		if isDuplicateDatabase(res.Err) {
			continue
		}
		t.Fatal(res.Err)
	}
	return fmt.Sprintf("postgres://solo:solo@127.0.0.1:5432/%s?sslmode=disable", name)
}

func isDuplicateDatabase(err error) bool {
	var pe *pgconn.PgError
	if errors.As(err, &pe) && pe.Code == "42P04" {
		return true
	}
	return strings.Contains(err.Error(), "SQLSTATE 42P04")
}
