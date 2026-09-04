package db

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/savad/sync-agent/internal/config"
)

// ---------------------------------------------------------------- SQLite ----

type sqliteDialect struct{}

func (sqliteDialect) driver() string { return "sqlite" }

func (sqliteDialect) dsn(cfg config.Database) (string, error) {
	path := strings.TrimSpace(cfg.FilePath)
	if path == "" {
		return "", fmt.Errorf("sqlite file path is required")
	}
	if cfg.Options != "" {
		return path + "?" + strings.TrimPrefix(cfg.Options, "?"), nil
	}
	return path, nil
}

func (sqliteDialect) placeholder(int) string { return "?" }

func (sqliteDialect) quoteIdent(ident string) string {
	return `"` + strings.ReplaceAll(ident, `"`, `""`) + `"`
}

func (sqliteDialect) limitClause(n int) string {
	if n <= 0 {
		return ""
	}
	return "LIMIT " + strconv.Itoa(n)
}

func (sqliteDialect) listTables(ctx context.Context, handle *sql.DB) ([]string, error) {
	const q = `SELECT name FROM sqlite_master
		WHERE type IN ('table','view') AND name NOT LIKE 'sqlite_%'
		ORDER BY name`
	return queryStrings(ctx, handle, q)
}

func (d sqliteDialect) listColumns(ctx context.Context, handle *sql.DB, _, table string) ([]Column, error) {
	rows, err := handle.QueryContext(ctx, fmt.Sprintf("PRAGMA table_info(%s)", d.quoteIdent(table)))
	if err != nil {
		return nil, fmt.Errorf("describe %s: %w", table, err)
	}
	defer rows.Close()
	var out []Column
	for rows.Next() {
		var (
			cid       int
			name      string
			dataType  sql.NullString
			notNull   int
			dfltValue sql.NullString
			pk        int
		)
		if err := rows.Scan(&cid, &name, &dataType, &notNull, &dfltValue, &pk); err != nil {
			return nil, fmt.Errorf("describe %s: %w", table, err)
		}
		out = append(out, Column{Name: name, Type: dataType.String, Nullable: notNull == 0})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("describe %s: %w", table, err)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("table %s not found", table)
	}
	return out, nil
}

// -------------------------------------------------------------- Postgres ----

type postgresDialect struct{}

func (postgresDialect) driver() string { return "pgx" }

func (postgresDialect) dsn(cfg config.Database) (string, error) {
	if cfg.Host == "" {
		return "", fmt.Errorf("postgresql host is required")
	}
	if cfg.Name == "" {
		return "", fmt.Errorf("postgresql database name is required")
	}
	port := cfg.Port
	if port == 0 {
		port = 5432
	}
	u := url.URL{
		Scheme: "postgres",
		Host:   fmt.Sprintf("%s:%d", cfg.Host, port),
		Path:   "/" + cfg.Name,
	}
	if cfg.User != "" {
		u.User = url.UserPassword(cfg.User, cfg.Password)
	}
	options := strings.TrimPrefix(strings.TrimSpace(cfg.Options), "?")
	if options == "" {
		options = "sslmode=prefer"
	}
	u.RawQuery = options
	return u.String(), nil
}

func (postgresDialect) placeholder(n int) string { return "$" + strconv.Itoa(n) }

func (postgresDialect) quoteIdent(ident string) string {
	return `"` + strings.ReplaceAll(ident, `"`, `""`) + `"`
}

func (postgresDialect) limitClause(n int) string {
	if n <= 0 {
		return ""
	}
	return "LIMIT " + strconv.Itoa(n)
}

func (postgresDialect) listTables(ctx context.Context, handle *sql.DB) ([]string, error) {
	const q = `SELECT table_schema || '.' || table_name
		FROM information_schema.tables
		WHERE table_type IN ('BASE TABLE','VIEW')
		  AND table_schema NOT IN ('pg_catalog','information_schema')
		ORDER BY table_schema, table_name`
	return queryStrings(ctx, handle, q)
}

func (postgresDialect) listColumns(ctx context.Context, handle *sql.DB, schema, table string) ([]Column, error) {
	const q = `SELECT column_name, data_type, is_nullable
		FROM information_schema.columns
		WHERE table_name = $1 AND ($2 = '' OR table_schema = $2)
		ORDER BY ordinal_position`
	return queryColumns(ctx, handle, q, table, schema)
}

// ------------------------------------------------------------- SQL Server ---

type mssqlDialect struct{}

func (mssqlDialect) driver() string { return "sqlserver" }

func (mssqlDialect) dsn(cfg config.Database) (string, error) {
	if cfg.Host == "" {
		return "", fmt.Errorf("sql server host is required")
	}
	if cfg.Name == "" {
		return "", fmt.Errorf("sql server database name is required")
	}
	host := cfg.Host
	if cfg.Port > 0 {
		host = fmt.Sprintf("%s:%d", cfg.Host, cfg.Port)
	}
	u := url.URL{Scheme: "sqlserver", Host: host}
	if cfg.User != "" {
		u.User = url.UserPassword(cfg.User, cfg.Password)
	}
	query := url.Values{}
	query.Set("database", cfg.Name)
	if options := strings.TrimPrefix(strings.TrimSpace(cfg.Options), "?"); options != "" {
		extra, err := url.ParseQuery(options)
		if err != nil {
			return "", fmt.Errorf("parse sql server options: %w", err)
		}
		for k, values := range extra {
			for _, v := range values {
				query.Set(k, v)
			}
		}
	}
	u.RawQuery = query.Encode()
	return u.String(), nil
}

func (mssqlDialect) placeholder(n int) string { return "@p" + strconv.Itoa(n) }

func (mssqlDialect) quoteIdent(ident string) string {
	return "[" + strings.ReplaceAll(ident, "]", "]]") + "]"
}

func (mssqlDialect) limitClause(n int) string {
	if n <= 0 {
		return ""
	}
	return fmt.Sprintf("OFFSET 0 ROWS FETCH NEXT %d ROWS ONLY", n)
}

func (mssqlDialect) listTables(ctx context.Context, handle *sql.DB) ([]string, error) {
	const q = `SELECT TABLE_SCHEMA + '.' + TABLE_NAME
		FROM INFORMATION_SCHEMA.TABLES
		WHERE TABLE_TYPE IN ('BASE TABLE','VIEW')
		ORDER BY TABLE_SCHEMA, TABLE_NAME`
	return queryStrings(ctx, handle, q)
}

func (mssqlDialect) listColumns(ctx context.Context, handle *sql.DB, schema, table string) ([]Column, error) {
	const q = `SELECT COLUMN_NAME, DATA_TYPE, IS_NULLABLE
		FROM INFORMATION_SCHEMA.COLUMNS
		WHERE TABLE_NAME = @p1 AND (@p2 = '' OR TABLE_SCHEMA = @p2)
		ORDER BY ORDINAL_POSITION`
	return queryColumns(ctx, handle, q, table, schema)
}

// ------------------------------------------------------------------ shared --

func queryStrings(ctx context.Context, handle *sql.DB, query string) ([]string, error) {
	rows, err := handle.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("list tables: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, fmt.Errorf("list tables: %w", err)
		}
		out = append(out, name)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list tables: %w", err)
	}
	return out, nil
}

func queryColumns(ctx context.Context, handle *sql.DB, query, table, schema string) ([]Column, error) {
	rows, err := handle.QueryContext(ctx, query, table, schema)
	if err != nil {
		return nil, fmt.Errorf("describe %s: %w", table, err)
	}
	defer rows.Close()
	var out []Column
	for rows.Next() {
		var name, dataType, nullable string
		if err := rows.Scan(&name, &dataType, &nullable); err != nil {
			return nil, fmt.Errorf("describe %s: %w", table, err)
		}
		out = append(out, Column{
			Name:     name,
			Type:     dataType,
			Nullable: strings.EqualFold(nullable, "YES"),
		})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("describe %s: %w", table, err)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("table %s not found", table)
	}
	return out, nil
}
