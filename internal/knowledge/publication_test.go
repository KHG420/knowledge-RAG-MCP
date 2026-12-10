package knowledge

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"strings"
	"testing"
)

// The fixture checks which SQL operations share the transaction and where a
// failed write stops it. Its in-memory rows represent one existing revision.
type publicationConn struct {
	failIndex  bool
	active     bool
	committed  bool
	rolledBack bool
	writes     []string
}

func (c *publicationConn) Connect(context.Context) (driver.Conn, error) { return c, nil }
func (c *publicationConn) Driver() driver.Driver                        { return nil }
func (c *publicationConn) Prepare(string) (driver.Stmt, error)          { return nil, driver.ErrSkip }
func (c *publicationConn) Close() error                                 { return nil }
func (c *publicationConn) Begin() (driver.Tx, error) {
	return c.BeginTx(context.Background(), driver.TxOptions{})
}
func (c *publicationConn) BeginTx(context.Context, driver.TxOptions) (driver.Tx, error) {
	c.active = true
	return c, nil
}
func (c *publicationConn) Commit() error   { c.committed, c.active = true, false; return nil }
func (c *publicationConn) Rollback() error { c.rolledBack, c.active = true, false; return nil }
func (c *publicationConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if !c.active {
		return nil, errors.New("verification outside transaction")
	}
	rows := &publicationRow{}
	if strings.Contains(query, "knowledge_bases") {
		rows.value = "claims"
	} else if args[1].Value == "original" {
		rows.value = "original"
	}
	return rows, nil
}
func (c *publicationConn) ExecContext(_ context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if !c.active {
		return nil, errors.New("write outside transaction")
	}
	if c.failIndex && strings.Contains(query, "INSERT INTO chunks_index") {
		return nil, errors.New("index write failed")
	}
	c.writes = append(c.writes, query)
	return driver.RowsAffected(1), nil
}

type publicationRow struct{ value string }

func (*publicationRow) Columns() []string { return []string{"id"} }
func (*publicationRow) Close() error      { return nil }
func (r *publicationRow) Next(values []driver.Value) error {
	if r.value == "" {
		return io.EOF
	}
	values[0] = r.value
	r.value = ""
	return nil
}

func TestPublicationReplacesOnlyAfterIndexWrite(t *testing.T) {
	for _, fail := range []bool{false, true} {
		conn := &publicationConn{failIndex: fail}
		db := sql.OpenDB(conn)
		backend := &MySQLBackend{db: db}
		doc := DocumentPublication{
			Meta: DocumentMeta{Slug: "replacement"}, Chunks: map[string]string{"000": "verified text"},
			Index:   &ChunksIndex{Chunks: []ChunkIndexEntry{{ID: "000", Terms: []TermFreq{{Term: "verified", Count: 1}}}}},
			RawText: "verified text", Source: []byte("verified text"), SourceExt: ".md",
		}
		err := backend.publishDocument(context.Background(), "claims", "original", doc)
		db.Close()
		writes := strings.Join(conn.writes, "\n")
		deleteOriginal := strings.Index(writes, "DELETE FROM documents")
		if fail {
			if err == nil || conn.committed || !conn.rolledBack || deleteOriginal >= 0 {
				t.Fatal("failed publication changed the original or failed to roll back")
			}
		} else if err != nil || !conn.committed || deleteOriginal < strings.Index(writes, "INSERT INTO inverted_index") {
			t.Fatalf("replacement committed out of order: %v", err)
		}
	}
}
