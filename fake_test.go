package nap

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"sync/atomic"
)

const (
	fakeDriverName = "nap-fake"
	brokenDSN      = "broken"
)

var (
	errBrokenDSN = errors.New("broken dsn")
	fakeOpener   = &fakeDriver{}
)

// Registered once: registering the same name twice panics with -count > 1.
func init() { sql.Register(fakeDriverName, fakeOpener) }

type fakeDriver struct{ opened, closed int32 }

func (d *fakeDriver) Open(string) (driver.Conn, error) {
	return nil, errors.New("unexpected call without connector")
}

func (d *fakeDriver) OpenConnector(dsn string) (driver.Connector, error) {
	if dsn == brokenDSN {
		return nil, errBrokenDSN
	}

	atomic.AddInt32(&d.opened, 1)

	return &fakeNode{
		onClose: func() { atomic.AddInt32(&d.closed, 1) },
	}, nil
}

type traceKey struct{}

type recorder struct {
	calls  []string
	traces []interface{}
}

type fakeNode struct {
	name    string
	rec     *recorder
	pingErr error
	onClose func()
}

func (n *fakeNode) Connect(context.Context) (driver.Conn, error) {
	return &fakeConn{node: n}, nil
}

func (n *fakeNode) Driver() driver.Driver { return nil }

func (n *fakeNode) Close() error {
	if n.onClose != nil {
		n.onClose()
	}

	return nil
}

func (n *fakeNode) record(ctx context.Context, op string) {
	n.rec.calls = append(n.rec.calls, n.name+":"+op)
	n.rec.traces = append(n.rec.traces, ctx.Value(traceKey{}))
}

type fakeConn struct{ node *fakeNode }

func (c *fakeConn) Prepare(string) (driver.Stmt, error) { return &fakeStmt{node: c.node}, nil }
func (c *fakeConn) Close() error                        { return nil }
func (c *fakeConn) Ping(context.Context) error          { return c.node.pingErr }

func (c *fakeConn) Begin() (driver.Tx, error) {
	return nil, errors.New("unexpected call without context")
}

func (c *fakeConn) BeginTx(ctx context.Context, _ driver.TxOptions) (driver.Tx, error) {
	c.node.record(ctx, "begin")

	return fakeTx{}, nil
}

type fakeTx struct{}

func (fakeTx) Commit() error   { return nil }
func (fakeTx) Rollback() error { return nil }

type fakeStmt struct{ node *fakeNode }

func (s *fakeStmt) Close() error  { return nil }
func (s *fakeStmt) NumInput() int { return -1 }

func (s *fakeStmt) Exec([]driver.Value) (driver.Result, error) {
	return nil, errors.New("unexpected call without context")
}

func (s *fakeStmt) Query([]driver.Value) (driver.Rows, error) {
	return nil, errors.New("unexpected call without context")
}

func (s *fakeStmt) ExecContext(ctx context.Context, _ []driver.NamedValue) (driver.Result, error) {
	s.node.record(ctx, "exec")

	return driver.RowsAffected(1), nil
}

func (s *fakeStmt) QueryContext(ctx context.Context, _ []driver.NamedValue) (driver.Rows, error) {
	s.node.record(ctx, "query")

	return &fakeRows{}, nil
}

type fakeRows struct{ done bool }

func (r *fakeRows) Columns() []string { return []string{"node"} }
func (r *fakeRows) Close() error      { return nil }

func (r *fakeRows) Next(dest []driver.Value) error {
	if r.done {
		return io.EOF
	}

	r.done = true
	dest[0] = ""

	return nil
}

func openFakes(names ...string) ([]*sql.DB, *recorder) {
	rec := &recorder{}
	dbs := make([]*sql.DB, 0, len(names))

	for _, name := range names {
		dbs = append(dbs, sql.OpenDB(&fakeNode{
			name: name,
			rec:  rec,
		}))
	}

	return dbs, rec
}
