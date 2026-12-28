package nap

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	_ "github.com/mattn/go-sqlite3"
)

func TestOpen(t *testing.T) {
	// https://www.sqlite.org/inmemorydb.html
	db, err := Open("sqlite3", ":memory:;:memory:;:memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()

	if err = db.Ping(); err != nil {
		t.Error(err)
	}

	if want, got := 3, len(db.pdbs); want != got {
		t.Errorf("Unexpected number of physical dbs. Got: %d, Want: %d", got, want)
	}
}

func TestClose(t *testing.T) {
	db, err := Open("sqlite3", ":memory:;:memory:;:memory:")
	if err != nil {
		t.Fatal(err)
	}

	if err = db.Close(); err != nil {
		t.Fatal(err)
	}

	if err = db.Ping(); err.Error() != "sql: database is closed" {
		t.Errorf("Physical dbs were not closed correctly. Got: %s", err)
	}
}

func TestOpenUnknownDriver(t *testing.T) {
	db, err := Open("nap-unregistered", "a;b")
	if db != nil {
		t.Errorf("Expected nil db, got: %v", db)
	}

	if err == nil || !strings.Contains(err.Error(), "unknown driver") {
		t.Errorf("Expected unknown driver error, got: %v", err)
	}
}

func TestOpenClosesPoolsOnPartialFailure(t *testing.T) {
	atomic.StoreInt32(&fakeOpener.opened, 0)
	atomic.StoreInt32(&fakeOpener.closed, 0)

	db, err := Open(fakeDriverName, "a;"+brokenDSN+";b")
	if db != nil {
		t.Errorf("Expected nil db, got: %v", db)
	}

	if !errors.Is(err, errBrokenDSN) {
		t.Errorf("Unexpected error. Got: %v, Want: %v", err, errBrokenDSN)
	}

	if got := atomic.LoadInt32(&fakeOpener.opened); got != 2 {
		t.Errorf("Unexpected number of opened pools. Got: %d, Want: 2", got)
	}

	if got := atomic.LoadInt32(&fakeOpener.closed); got != 2 {
		t.Errorf("Unexpected number of closed pools. Got: %d, Want: 2", got)
	}
}

func TestNew(t *testing.T) {
	dbs, rec := openFakes("master", "replica1", "replica2")
	master := dbs[0]

	db, err := New(dbs...)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()

	if _, err = db.Exec("DELETE FROM t"); err != nil {
		t.Fatal(err)
	}

	for i := 0; i < 4; i++ {
		if err = scan(db.QueryRow("SELECT 1")); err != nil {
			t.Fatal(err)
		}
	}

	want := []string{"master:exec", "replica1:query", "replica2:query", "master:query", "replica1:query"}
	if !reflect.DeepEqual(rec.calls, want) {
		t.Errorf("Unexpected calls. Got: %v, Want: %v", rec.calls, want)
	}

	dbs[0] = dbs[1]
	if db.Master() != master {
		t.Error("Changing the caller's slice changed the topology")
	}
}

func TestNewRejectsInvalidInput(t *testing.T) {
	db, err := New()
	if db != nil || err == nil {
		t.Errorf("Expected nil db and an error without databases. Got: %v, %v", db, err)
	}

	dbs, _ := openFakes("master")
	first := dbs[0]
	defer func() { _ = first.Close() }()

	db, err = New(first, nil)
	if db != nil || err == nil {
		t.Fatalf("Expected nil db and an error for a nil database. Got: %v, %v", db, err)
	}

	if !strings.Contains(err.Error(), "1") {
		t.Errorf("Error does not name the position of the nil database: %s", err)
	}

	if err = first.Ping(); err != nil {
		t.Errorf("Rejected input was closed: %s", err)
	}
}

func TestNewCloseClosesAll(t *testing.T) {
	dbs, _ := openFakes("master", "replica1", "replica2")

	db, err := New(dbs...)
	if err != nil {
		t.Fatal(err)
	}

	if err = db.Close(); err != nil {
		t.Fatal(err)
	}

	for i, pdb := range dbs {
		if err = pdb.Ping(); err == nil {
			t.Errorf("Physical db %d was not closed", i)
		}
	}
}

func TestNewPingReportsUnreachableReplica(t *testing.T) {
	errUnreachable := errors.New("unreachable")

	db, err := New(
		sql.OpenDB(&fakeNode{}),
		sql.OpenDB(&fakeNode{pingErr: errUnreachable}),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()

	if err = db.Ping(); !errors.Is(err, errUnreachable) {
		t.Errorf("Unexpected Ping error. Got: %v, Want: %v", err, errUnreachable)
	}

	if err = db.PingContext(context.Background()); !errors.Is(err, errUnreachable) {
		t.Errorf("Unexpected PingContext error. Got: %v, Want: %v", err, errUnreachable)
	}
}

func TestNewPassesContext(t *testing.T) {
	dbs, rec := openFakes("master", "replica1")

	db, err := New(dbs...)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()

	ctx := context.WithValue(context.Background(), traceKey{}, "t1")

	if _, err = db.ExecContext(ctx, "DELETE FROM t"); err != nil {
		t.Fatal(err)
	}

	if err = scan(db.QueryRowContext(ctx, "SELECT 1")); err != nil {
		t.Fatal(err)
	}

	// Covers both the replica and the master branch of QueryContext.
	for _, query := range []string{"SELECT 1", "SELECT 1 FOR UPDATE"} {
		if err = drain(db.QueryContext(ctx, query)); err != nil {
			t.Fatal(err)
		}
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}

	if err = tx.Rollback(); err != nil {
		t.Fatal(err)
	}

	want := []interface{}{"t1", "t1", "t1", "t1", "t1"}
	if !reflect.DeepEqual(rec.traces, want) {
		t.Errorf("Context did not reach the driver. Got: %v, Want: %v", rec.traces, want)
	}
}
