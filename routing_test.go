package nap

import (
	"context"
	"database/sql"
	"reflect"
	"testing"
)

type operation struct {
	name string
	run  func(db *DB) error
}

var readOperations = []struct {
	name string
	run  func(db *DB, query string) error
}{
	{
		name: "Query",
		run: func(db *DB, query string) error {
			return drain(db.Query(query))
		},
	},
	{
		name: "QueryContext",
		run: func(db *DB, query string) error {
			return drain(db.QueryContext(context.Background(), query))
		},
	},
	{
		name: "QueryRow",
		run: func(db *DB, query string) error {
			return scan(db.QueryRow(query))
		},
	},
	{
		name: "QueryRowContext",
		run: func(db *DB, query string) error {
			return scan(db.QueryRowContext(context.Background(), query))
		},
	},
}

func drain(rows *sql.Rows, err error) error {
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()

	for rows.Next() {
	}

	return rows.Err()
}

func scan(row *sql.Row) error {
	var node string

	return row.Scan(&node)
}

func newRoutingDB(t *testing.T, names ...string) (*DB, *recorder) {
	t.Helper()

	dbs, rec := openFakes(names...)
	db := &DB{}
	db.Append(dbs...)

	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})

	return db, rec
}

func repeat(t *testing.T, db *DB, times int, run func(db *DB) error) {
	t.Helper()

	for i := 0; i < times; i++ {
		if err := run(db); err != nil {
			t.Fatal(err)
		}
	}
}

func assertCalls(t *testing.T, rec *recorder, want ...string) {
	t.Helper()

	if !reflect.DeepEqual(rec.calls, want) {
		t.Errorf("Unexpected calls. Got: %v, Want: %v", rec.calls, want)
	}
}

func execInTx(tx *sql.Tx, err error) error {
	if err != nil {
		return err
	}

	if _, err = tx.Exec("DELETE FROM t"); err != nil {
		_ = tx.Rollback()

		return err
	}

	return tx.Commit()
}

func TestRoutingWritesAndTransactions(t *testing.T) {
	exec := []string{"master:exec", "master:exec", "master:exec"}
	transaction := []string{
		"master:begin", "master:exec",
		"master:begin", "master:exec",
		"master:begin", "master:exec",
	}

	cases := []struct {
		operation
		want []string
	}{
		{
			operation: operation{
				name: "Exec",
				run: func(db *DB) error {
					_, err := db.Exec("DELETE FROM t")

					return err
				},
			},
			want: exec,
		},
		{
			operation: operation{
				name: "ExecContext",
				run: func(db *DB) error {
					_, err := db.ExecContext(context.Background(), "DELETE FROM t")

					return err
				},
			},
			want: exec,
		},
		{
			operation: operation{
				name: "Begin",
				run: func(db *DB) error {
					return execInTx(db.Begin())
				},
			},
			want: transaction,
		},
		{
			operation: operation{
				name: "BeginTx",
				run: func(db *DB) error {
					return execInTx(db.BeginTx(context.Background(), nil))
				},
			},
			want: transaction,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			db, rec := newRoutingDB(t, "master", "replica1", "replica2")

			repeat(t, db, 3, c.run)
			assertCalls(t, rec, c.want...)
		})
	}
}

func TestRoutingLockingReads(t *testing.T) {
	queries := []string{"SELECT 1 FOR UPDATE", "select 1 for update", "LOCK TABLE t"}

	for _, op := range readOperations {
		for _, query := range queries {
			t.Run(op.name+"/"+query, func(t *testing.T) {
				db, rec := newRoutingDB(t, "master", "replica1", "replica2")

				if err := op.run(db, query); err != nil {
					t.Fatal(err)
				}

				// A locking read must not advance the rotation.
				if err := scan(db.QueryRow("SELECT 1")); err != nil {
					t.Fatal(err)
				}

				assertCalls(t, rec, "master:query", "replica1:query")
			})
		}
	}
}

func TestRoutingPlainReadsRotate(t *testing.T) {
	want := []string{"replica1:query", "replica2:query", "master:query", "replica1:query"}

	for _, op := range readOperations {
		t.Run(op.name, func(t *testing.T) {
			db, rec := newRoutingDB(t, "master", "replica1", "replica2")

			repeat(t, db, 4, func(db *DB) error {
				return op.run(db, "SELECT 1")
			})
			assertCalls(t, rec, want...)
		})
	}

	// Current behaviour: a write sent through QueryRow* is routed as a read.
	t.Run("InsertReturning", func(t *testing.T) {
		db, rec := newRoutingDB(t, "master", "replica1", "replica2")

		repeat(t, db, 4, func(db *DB) error {
			return scan(db.QueryRowContext(context.Background(), "INSERT INTO t DEFAULT VALUES RETURNING id"))
		})
		assertCalls(t, rec, want...)
	})
}

func TestRoutingSingleNode(t *testing.T) {
	db, rec := newRoutingDB(t, "master")

	if _, err := db.Exec("DELETE FROM t"); err != nil {
		t.Fatal(err)
	}

	for _, op := range readOperations {
		if err := op.run(db, "SELECT 1"); err != nil {
			t.Fatal(err)
		}
	}

	assertCalls(t, rec, "master:exec", "master:query", "master:query", "master:query", "master:query")
}

func TestRoutingPreparedStatements(t *testing.T) {
	prepares := []struct {
		name string
		run  func(db *DB) (Stmt, error)
	}{
		{
			name: "Prepare",
			run: func(db *DB) (Stmt, error) {
				return db.Prepare("SELECT 1")
			},
		},
		{
			name: "PrepareContext",
			run: func(db *DB) (Stmt, error) {
				return db.PrepareContext(context.Background(), "SELECT 1")
			},
		},
	}

	rotation := []string{"replica1:query", "replica2:query", "master:query"}

	executions := []struct {
		name string
		run  func(s Stmt) error
		want []string
	}{
		{
			name: "Exec",
			run: func(s Stmt) error {
				_, err := s.Exec()

				return err
			},
			want: []string{"master:exec", "master:exec", "master:exec"},
		},
		{
			name: "Query",
			run: func(s Stmt) error {
				return drain(s.Query())
			},
			want: rotation,
		},
		{
			name: "QueryRow",
			run: func(s Stmt) error {
				return scan(s.QueryRow())
			},
			want: rotation,
		},
	}

	for _, prepare := range prepares {
		for _, execution := range executions {
			t.Run(prepare.name+"/"+execution.name, func(t *testing.T) {
				db, rec := newRoutingDB(t, "master", "replica1", "replica2")

				s, err := prepare.run(db)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = s.Close() }()

				repeat(t, db, 3, func(*DB) error {
					return execution.run(s)
				})
				assertCalls(t, rec, execution.want...)
			})
		}
	}
}
