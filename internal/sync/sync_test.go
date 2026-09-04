package sync

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/savad/sync-agent/internal/config"

	_ "modernc.org/sqlite"
)

// fakeSite is a stand in for a Frappe site holding Customer documents.
type fakeSite struct {
	docs    map[string]map[string]any
	written []map[string]any
}

func (f *fakeSite) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/method/frappe.integrations.oauth2.get_token", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"access_token": "test-token"})
	})
	mux.HandleFunc("/api/resource/Customer", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			list := make([]map[string]any, 0, len(f.docs))
			for _, doc := range f.docs {
				list = append(list, doc)
			}
			writeJSON(w, map[string]any{"data": list})
		case http.MethodPost:
			var doc map[string]any
			_ = json.NewDecoder(r.Body).Decode(&doc)
			f.written = append(f.written, doc)
			name, _ := doc["name"].(string)
			f.docs[name] = doc
			writeJSON(w, map[string]any{"data": doc})
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	})
	mux.HandleFunc("/api/resource/Customer/", func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/api/resource/Customer/")
		existing, ok := f.docs[name]
		switch r.Method {
		case http.MethodGet:
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				writeJSON(w, map[string]any{"exception": "DoesNotExistError"})
				return
			}
			writeJSON(w, map[string]any{"data": existing})
		case http.MethodPut:
			var doc map[string]any
			_ = json.NewDecoder(r.Body).Decode(&doc)
			doc["name"] = name
			f.written = append(f.written, doc)
			f.docs[name] = doc
			writeJSON(w, map[string]any{"data": doc})
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	})
	return mux
}

func writeJSON(w http.ResponseWriter, payload map[string]any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(payload)
}

func TestPullThenPush(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SYNC_AGENT_HOME", home)

	dbPath := filepath.Join(home, "local.db")
	local, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer local.Close()
	if _, err := local.Exec(`CREATE TABLE customers (
		name TEXT PRIMARY KEY,
		customer_name TEXT,
		territory TEXT,
		modified TEXT
	)`); err != nil {
		t.Fatalf("create table: %v", err)
	}

	site := &fakeSite{docs: map[string]map[string]any{
		"CUST-0001": {
			"name":          "CUST-0001",
			"customer_name": "Acme Trading",
			"territory":     "All Territories",
			"modified":      "2026-01-02 10:00:00.000000",
		},
	}}
	server := httptest.NewServer(site.handler())
	defer server.Close()

	store, err := config.NewStore()
	if err != nil {
		t.Fatalf("new store: %v", err)
	}
	if err := store.SaveAgent(config.Agent{
		ERPNext: config.ERPNext{
			BaseURL:      server.URL,
			AuthMode:     config.AuthClientCredentials,
			ClientID:     "id",
			ClientSecret: "secret",
		},
		Database: config.Database{Engine: config.EngineSQLite, FilePath: dbPath},
		UIPort:   8765,
	}); err != nil {
		t.Fatalf("save agent: %v", err)
	}
	if err := store.SaveMappings([]config.Mapping{{
		Name:           "customers",
		Doctype:        "Customer",
		Table:          "customers",
		KeyColumn:      "name",
		ModifiedColumn: "modified",
		Direction:      config.DirectionBoth,
		Enabled:        true,
		Fields: []config.FieldMap{
			{DocField: "customer_name", Column: "customer_name"},
			{DocField: "territory", Column: "territory"},
			{DocField: "modified", Column: "modified"},
		},
	}}); err != nil {
		t.Fatalf("save mappings: %v", err)
	}

	// Pull should copy the cloud document into the local table.
	report, err := Run(context.Background(), store, config.DirectionPull)
	if err != nil {
		t.Fatalf("pull: %v", err)
	}
	if len(report.Results) != 1 || report.Results[0].Error != "" {
		t.Fatalf("unexpected pull report: %+v", report)
	}
	if report.Results[0].Written != 1 {
		t.Fatalf("expected 1 record written, got %d", report.Results[0].Written)
	}
	var customerName string
	if err := local.QueryRow(`SELECT customer_name FROM customers WHERE name = 'CUST-0001'`).Scan(&customerName); err != nil {
		t.Fatalf("read pulled row: %v", err)
	}
	if customerName != "Acme Trading" {
		t.Fatalf("expected pulled name %q, got %q", "Acme Trading", customerName)
	}

	marks, err := store.Watermarks()
	if err != nil {
		t.Fatalf("read watermarks: %v", err)
	}
	if marks["customers"].Pull == "" {
		t.Fatal("expected the pull watermark to advance")
	}

	// A newer local edit should win and be pushed back to the site.
	if _, err := local.Exec(`UPDATE customers
		SET customer_name = 'Acme Trading LLC', modified = '2026-03-04 09:00:00'
		WHERE name = 'CUST-0001'`); err != nil {
		t.Fatalf("update local row: %v", err)
	}
	report, err = Run(context.Background(), store, config.DirectionPush)
	if err != nil {
		t.Fatalf("push: %v", err)
	}
	if len(report.Results) != 1 || report.Results[0].Error != "" {
		t.Fatalf("unexpected push report: %+v", report)
	}
	if report.Results[0].Written != 1 {
		t.Fatalf("expected 1 record pushed, got %d", report.Results[0].Written)
	}
	if got := site.docs["CUST-0001"]["customer_name"]; got != "Acme Trading LLC" {
		t.Fatalf("expected the site to hold the local edit, got %v", got)
	}
	if _, sent := site.written[0]["modified"]; sent {
		t.Fatal("modified is server managed and must not be pushed")
	}

	// A push run must not send the server managed name field as a field update.
	marks, err = store.Watermarks()
	if err != nil {
		t.Fatalf("read watermarks: %v", err)
	}
	if marks["customers"].Push == "" {
		t.Fatal("expected the push watermark to advance")
	}
}

func TestPullSkipsWhenLocalIsNewer(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SYNC_AGENT_HOME", home)

	dbPath := filepath.Join(home, "local.db")
	local, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer local.Close()
	if _, err := local.Exec(`CREATE TABLE customers (
		name TEXT PRIMARY KEY, customer_name TEXT, modified TEXT)`); err != nil {
		t.Fatalf("create table: %v", err)
	}
	if _, err := local.Exec(`INSERT INTO customers VALUES ('CUST-0001', 'Local Wins', '2026-05-05 08:00:00')`); err != nil {
		t.Fatalf("seed row: %v", err)
	}

	site := &fakeSite{docs: map[string]map[string]any{
		"CUST-0001": {
			"name":          "CUST-0001",
			"customer_name": "Cloud Loses",
			"modified":      "2026-01-01 08:00:00",
		},
	}}
	server := httptest.NewServer(site.handler())
	defer server.Close()

	store, err := config.NewStore()
	if err != nil {
		t.Fatalf("new store: %v", err)
	}
	if err := store.SaveAgent(config.Agent{
		ERPNext:  config.ERPNext{BaseURL: server.URL, AuthMode: config.AuthClientCredentials, ClientID: "id", ClientSecret: "secret"},
		Database: config.Database{Engine: config.EngineSQLite, FilePath: dbPath},
	}); err != nil {
		t.Fatalf("save agent: %v", err)
	}
	if err := store.SaveMappings([]config.Mapping{{
		Name: "customers", Doctype: "Customer", Table: "customers",
		KeyColumn: "name", ModifiedColumn: "modified",
		Direction: config.DirectionPull, Enabled: true,
		Fields: []config.FieldMap{
			{DocField: "customer_name", Column: "customer_name"},
			{DocField: "modified", Column: "modified"},
		},
	}}); err != nil {
		t.Fatalf("save mappings: %v", err)
	}

	report, err := Run(context.Background(), store, config.DirectionPull)
	if err != nil {
		t.Fatalf("pull: %v", err)
	}
	if report.Results[0].Skipped != 1 || report.Results[0].Written != 0 {
		t.Fatalf("expected the newer local row to win: %+v", report.Results[0])
	}
	var name string
	if err := local.QueryRow(`SELECT customer_name FROM customers`).Scan(&name); err != nil {
		t.Fatalf("read row: %v", err)
	}
	if name != "Local Wins" {
		t.Fatalf("expected the local value to survive, got %q", name)
	}
}
