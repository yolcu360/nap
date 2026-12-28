# Nap

Nap is a library that abstracts access to master-slave physical SQL servers topologies as a single logical database mimicking the standard `sql.DB` APIs.

Nap requires Go version 1.18 or greater.

## Install
```shell
$ go get github.com/yolcu360/nap
```

## Usage
```go
package main

import (
  "database/sql"
  "log"

  _ "github.com/go-sql-driver/mysql" // Any sql.DB works
  "github.com/yolcu360/nap"
)

func main() {
  master, err := sql.Open("mysql", "user:password@tcp(master)/dbname")
  if err != nil {
    log.Fatal(err)
  }

  slave, err := sql.Open("mysql", "user:password@tcp(slave01)/dbname")
  if err != nil {
    log.Fatal(err)
  }

  // The first database is the master, the rest are slaves.
  // On success db owns them: db.Close() closes them all.
  db, err := nap.New(master, slave)
  if err != nil {
    log.Fatal(err)
  }
  defer db.Close()

  if err := db.Ping(); err != nil {
    log.Fatalf("Some physical database is unreachable: %s", err)
  }

  // Read queries are distributed with Query and QueryRow.
  // Always use Query or QueryRow for SELECTS
  // Load distribution is round-robin only for now.
  var count int
  err = db.QueryRow("SELECT COUNT(*) FROM sometable").Scan(&count)
  if err != nil {
    log.Fatal(err)
  }

  // Write queries are directed to the master with Exec.
  // Always use Exec for INSERTS, UPDATES
  _, err = db.Exec("UPDATE sometable SET something = 1")
  if err != nil {
    log.Fatal(err)
  }

  // Prepared statements are aggregates. If any of the underlying
  // physical databases fails to prepare the statement, the call will
  // return an error.
  stmt, err := db.Prepare("SELECT * FROM sometable WHERE something = ?")
  if err != nil {
    log.Fatal(err)
  }
  defer stmt.Close()

  rows, err := stmt.Query(1)
  if err != nil {
    log.Fatal(err)
  }
  if err = rows.Close(); err != nil {
    log.Fatal(err)
  }

  // Transactions always use the master
  tx, err := db.Begin()
  if err != nil {
    log.Fatal(err)
  }
  // Do something transactional ...
  if err = tx.Commit(); err != nil {
    log.Fatal(err)
  }

  // If needed, one can access the master or the next database
  // in the read rotation explicitly.
  primary, replica := db.Master(), db.Slave()
  log.Println(primary.Stats().OpenConnections, replica.Stats().OpenConnections)
}
```

### Opening databases
`nap.New` accepts any `*sql.DB`, including ones opened with an instrumented driver. An empty list or a `nil` database is an error, and in that case the databases remain yours to close.

`nap.Open(driverName, dsns)` opens a `;` separated list of DSNs with `database/sql`, the first one being the master. It adds no instrumentation, and you have to import the driver yourself. A DSN must not contain ";" itself, e.g. in a password; use `nap.New` in that case.

### Routing
* `Exec`, `ExecContext` and transactions use the master.
* `Query`, `QueryRow` and their `Context` variants use the master when the query text contains `FOR UPDATE` or `LOCK` (a case-insensitive substring match).
* All other reads are distributed round-robin across all databases, including the master.
* On prepared statements, `Exec` uses the master, while `Query` and `QueryRow` are always distributed round-robin, whatever the query text.

Routing does not look at the statement type: a write that returns rows (`INSERT`, `UPDATE` or `DELETE ... RETURNING`) run with `Query`, `QueryRow` or their `Context` variants is routed like a read. Use `db.Master()` or a transaction for it.

## Todo
* Support other slave load balancing algorithms.

## License
See [LICENSE](LICENSE)
