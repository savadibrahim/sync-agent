// Package db offers one small interface over SQLite, SQL Server and
// PostgreSQL so the sync engine does not care which local database is in use.
package db

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/savad/sync-agent/internal/config"

	_ "github.com/jackc/pgx/v5/stdlib"
	_ "github.com/microsoft/go-mssqldb"
	_ "modernc.org/sqlite"
)

// TimeLayout is how timestamps are handed to and from ERPNext.
const TimeLayout = "2006-01-02 15:04:05"

// Column describes one column of a local table.
type Column struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	Nullable bool   `json:"nullable"`
}

// Row is one local record with normalised, JSON friendly values.
type Row map[string]any

// dialect carries the differences between the supported engines.
type dialect interface {
	driver() string
	dsn(cfg config.Database) (string, error)
	placeholder(n int) string
	quoteIdent(ident string) string
	limitClause(n int) string
	listTables(ctx context.Context, db *sql.DB) ([]string, error)
	listColumns(ctx context.Context, db *sql.DB, schema, table string) ([]Column, error)
}

// Adapter is a live connection to the local database.
type Adapter struct {
	db *sql.DB
	d  dialect
}

// Open connects to the configured engine and verifies the connection.
func Open(ctx context.Context, cfg config.Database) (*Adapter, error) {
	var d dialect
	switch cfg.Engine {
	case config.EngineSQLite:
		d = sqliteDialect{}
	case config.EnginePostgres:
		d = postgresDialect{}
	case config.EngineMSSQL:
		d = mssqlDialect{}
	case "":
		return nil, fmt.Errorf("database engine is required")
	default:
		return nil, fmt.Errorf("unsupported database engine %q", cfg.Engine)
	}
	dsn, err := d.dsn(cfg)
	if err != nil {
		return nil, err
	}
	handle, err := sql.Open(d.driver(), dsn)
	if err != nil {
		return nil, fmt.Errorf("open %s connection: %w", cfg.Engine, err)
	}
	handle.SetMaxOpenConns(4)
	handle.SetMaxIdleConns(2)
	handle.SetConnMaxLifetime(30 * time.Minute)
	if err := handle.PingContext(ctx); err != nil {
		handle.Close()
		return nil, fmt.Errorf("connect to %s: %w", cfg.Engine, err)
	}
	return &Adapter{db: handle, d: d}, nil
}

// Close releases the connection pool.
func (a *Adapter) Close() error { return a.db.Close() }

// Ping checks the connection is still usable.
func (a *Adapter) Ping(ctx context.Context) error { return a.db.PingContext(ctx) }

// ListTables returns the user tables, schema qualified where the engine uses schemas.
func (a *Adapter) ListTables(ctx context.Context) ([]string, error) {
	return a.d.listTables(ctx, a.db)
}

// ListColumns returns the columns of one table, which may be schema qualified.
func (a *Adapter) ListColumns(ctx context.Context, table string) ([]Column, error) {
	schema, name := splitTable(table)
	return a.d.listColumns(ctx, a.db, schema, name)
}

// Row loads a single record by key, or reports false when it is missing.
func (a *Adapter) Row(ctx context.Context, table, keyColumn string, key any, columns []string, matchColumn, matchValue string) (Row, bool, error) {
	if len(columns) == 0 {
		return nil, false, fmt.Errorf("no columns requested from %s", table)
	}
	selected := make([]string, 0, len(columns))
	for _, c := range columns {
		selected = append(selected, a.quote(c))
	}
	args := []any{key}
	query := fmt.Sprintf("SELECT %s FROM %s WHERE %s = %s",
		strings.Join(selected, ", "), a.quote(table), a.quote(keyColumn), a.d.placeholder(1))
	if matchColumn != "" && matchValue != "" {
		query += fmt.Sprintf(" AND %s = %s", a.quote(matchColumn), a.d.placeholder(2))
		args = append(args, matchValue)
	}
	rows, err := a.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, false, fmt.Errorf("read %s: %w", table, err)
	}
	defer rows.Close()
	out, err := scanRows(rows, 1)
	if err != nil {
		return nil, false, fmt.Errorf("read %s: %w", table, err)
	}
	if len(out) == 0 {
		return nil, false, nil
	}
	return out[0], true, nil
}

// FetchSince reads records changed after the given watermark, oldest first.
// When watermarkColumn is empty every record is returned, ordered by key.
func (a *Adapter) FetchSince(ctx context.Context, table string, columns []string, watermarkColumn, keyColumn, since string, limit int, matchColumn, matchValue string) ([]Row, error) {
	if len(columns) == 0 {
		return nil, fmt.Errorf("no columns requested from %s", table)
	}
	selected := make([]string, 0, len(columns))
	for _, c := range columns {
		selected = append(selected, a.quote(c))
	}
	orderBy := watermarkColumn
	if orderBy == "" {
		orderBy = keyColumn
	}
	var (
		builder strings.Builder
		args    []any
	)
	fmt.Fprintf(&builder, "SELECT %s FROM %s", strings.Join(selected, ", "), a.quote(table))
	var wheres []string
	if watermarkColumn != "" && since != "" {
		wheres = append(wheres, fmt.Sprintf("%s > %s", a.quote(watermarkColumn), a.d.placeholder(len(args)+1)))
		args = append(args, since)
	}
	if matchColumn != "" && matchValue != "" {
		wheres = append(wheres, fmt.Sprintf("%s = %s", a.quote(matchColumn), a.d.placeholder(len(args)+1)))
		args = append(args, matchValue)
	}
	if len(wheres) > 0 {
		fmt.Fprintf(&builder, " WHERE %s", strings.Join(wheres, " AND "))
	}
	fmt.Fprintf(&builder, " ORDER BY %s ASC %s", a.quote(orderBy), a.d.limitClause(limit))
	rows, err := a.db.QueryContext(ctx, builder.String(), args...)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", table, err)
	}
	defer rows.Close()
	out, err := scanRows(rows, limit)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", table, err)
	}
	return out, nil
}

// ListKeys returns the key values for a table, optionally limited to rows
// whose match column equals matchValue. total is the full count.
func (a *Adapter) ListKeys(ctx context.Context, table, keyColumn, matchColumn, matchValue string, limit int) ([]string, int, error) {
	args := []any{}
	where := ""
	if matchColumn != "" && matchValue != "" {
		where = fmt.Sprintf(" WHERE %s = %s", a.quote(matchColumn), a.d.placeholder(1))
		args = append(args, matchValue)
	}
	var total int
	countQuery := fmt.Sprintf("SELECT COUNT(*) FROM %s%s", a.quote(table), where)
	if err := a.db.QueryRowContext(ctx, countQuery, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count %s: %w", table, err)
	}
	listQuery := fmt.Sprintf("SELECT %s FROM %s%s ORDER BY %s ASC %s",
		a.quote(keyColumn), a.quote(table), where, a.quote(keyColumn), a.d.limitClause(limit))
	rows, err := a.db.QueryContext(ctx, listQuery, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("list %s: %w", table, err)
	}
	defer rows.Close()
	names := []string{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, 0, fmt.Errorf("list %s: %w", table, err)
		}
		names = append(names, name)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("list %s: %w", table, err)
	}
	return names, total, nil
}

// Upsert updates the record matching the key column and inserts it when the
// update touched nothing. This works on every engine and needs no unique index.
func (a *Adapter) Upsert(ctx context.Context, table, keyColumn string, row Row, matchColumn, matchValue string) error {
	key, ok := row[keyColumn]
	if !ok {
		return fmt.Errorf("row for %s is missing key column %s", table, keyColumn)
	}
	updated, err := a.update(ctx, table, keyColumn, key, row, matchColumn, matchValue)
	if err != nil {
		return err
	}
	if updated {
		return nil
	}
	return a.insert(ctx, table, row)
}

func (a *Adapter) update(ctx context.Context, table, keyColumn string, key any, row Row, matchColumn, matchValue string) (bool, error) {
	assignments := make([]string, 0, len(row))
	args := make([]any, 0, len(row)+1)
	for _, name := range sortedKeys(row) {
		if name == keyColumn {
			continue
		}
		assignments = append(assignments, fmt.Sprintf("%s = %s", a.quote(name), a.d.placeholder(len(args)+1)))
		args = append(args, row[name])
	}
	if len(assignments) == 0 {
		// Nothing but the key is mapped, so treat an existing row as current.
		_, found, err := a.Row(ctx, table, keyColumn, key, []string{keyColumn}, matchColumn, matchValue)
		return found, err
	}
	query := fmt.Sprintf("UPDATE %s SET %s WHERE %s = %s",
		a.quote(table), strings.Join(assignments, ", "), a.quote(keyColumn), a.d.placeholder(len(args)+1))
	args = append(args, key)
	if matchColumn != "" && matchValue != "" {
		query += fmt.Sprintf(" AND %s = %s", a.quote(matchColumn), a.d.placeholder(len(args)+1))
		args = append(args, matchValue)
	}
	res, err := a.db.ExecContext(ctx, query, args...)
	if err != nil {
		return false, fmt.Errorf("update %s: %w", table, err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		// Fall back to a lookup when the driver cannot report row counts.
		_, found, lookupErr := a.Row(ctx, table, keyColumn, key, []string{keyColumn}, matchColumn, matchValue)
		if lookupErr != nil {
			return false, lookupErr
		}
		return found, nil
	}
	return affected > 0, nil
}

func (a *Adapter) insert(ctx context.Context, table string, row Row) error {
	names := sortedKeys(row)
	columns := make([]string, 0, len(names))
	markers := make([]string, 0, len(names))
	args := make([]any, 0, len(names))
	for i, name := range names {
		columns = append(columns, a.quote(name))
		markers = append(markers, a.d.placeholder(i+1))
		args = append(args, row[name])
	}
	query := fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s)",
		a.quote(table), strings.Join(columns, ", "), strings.Join(markers, ", "))
	if _, err := a.db.ExecContext(ctx, query, args...); err != nil {
		return fmt.Errorf("insert into %s: %w", table, err)
	}
	return nil
}

// quote quotes an identifier, handling schema qualified names.
func (a *Adapter) quote(ident string) string {
	parts := strings.Split(ident, ".")
	for i, p := range parts {
		parts[i] = a.d.quoteIdent(p)
	}
	return strings.Join(parts, ".")
}

func splitTable(table string) (schema, name string) {
	if i := strings.LastIndex(table, "."); i >= 0 {
		return table[:i], table[i+1:]
	}
	return "", table
}

func sortedKeys(row Row) []string {
	keys := make([]string, 0, len(row))
	for k := range row {
		keys = append(keys, k)
	}
	// Stable order keeps generated SQL predictable and cacheable.
	for i := 1; i < len(keys); i++ {
		for j := i; j > 0 && keys[j] < keys[j-1]; j-- {
			keys[j], keys[j-1] = keys[j-1], keys[j]
		}
	}
	return keys
}

func scanRows(rows *sql.Rows, limit int) ([]Row, error) {
	names, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	var out []Row
	for rows.Next() {
		holders := make([]any, len(names))
		for i := range holders {
			holders[i] = new(any)
		}
		if err := rows.Scan(holders...); err != nil {
			return nil, err
		}
		row := make(Row, len(names))
		for i, name := range names {
			row[name] = normalise(*(holders[i].(*any)))
		}
		out = append(out, row)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out, rows.Err()
}

// normalise turns driver specific values into plain JSON friendly ones.
func normalise(value any) any {
	switch v := value.(type) {
	case nil:
		return nil
	case []byte:
		return string(v)
	case time.Time:
		return v.Format(TimeLayout)
	default:
		return v
	}
}
