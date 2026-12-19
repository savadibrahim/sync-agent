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
	"github.com/savad/sync-agent/internal/erpnext"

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
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/resource/Custom Field") {
			writeJSON(w, map[string]any{"data": map[string]any{
				"name":      "Customer-sync_local_name",
				"fieldname": "sync_local_name",
			}})
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, payload map[string]any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(payload)
}

func TestValueOrDefault(t *testing.T) {
	if v, ok := valueOrDefault(nil, true, "Both"); !ok || v != "Both" {
		t.Fatalf("blank should use default, got %v %v", v, ok)
	}
	if v, ok := valueOrDefault("Sales", true, "Both"); !ok || v != "Sales" {
		t.Fatalf("present value should win, got %v", v)
	}
	if _, ok := valueOrDefault(nil, false, ""); ok {
		t.Fatal("missing value without a default should be skipped")
	}
	if v, ok := valueOrDefault("2026-09-22 16:38:19.799306", true, ""); !ok || v != "2026-09-22T16:38:19.799Z" {
		t.Fatalf("ERPNext datetime should be stored as ISO, got %v", v)
	}
}

func TestSellingPricePrefersStandardSelling(t *testing.T) {
	rates := map[string]float64{}
	rank := map[string]int{}
	considerSellingPrice(rates, rank, erpnext.Doc{
		"item_code": "LOGITECH M171", "price_list": "Standard Buying", "price_list_rate": 24, "selling": 0,
	})
	considerSellingPrice(rates, rank, erpnext.Doc{
		"item_code": "LOGITECH M171", "price_list": "Standard Selling", "price_list_rate": 25.5, "selling": 1,
	})
	considerSellingPrice(rates, rank, erpnext.Doc{
		"item_code": "LOGITECH M171", "price_list": "Standard Selling", "price_list_rate": 99, "selling": 1, "customer": "Acme",
	})
	if rates["LOGITECH M171"] != 25.5 {
		t.Fatalf("selling rate = %v", rates["LOGITECH M171"])
	}
	doc := erpnext.Doc{"name": "LOGITECH M171", "item_code": "LOGITECH M171", "standard_rate": float64(0)}
	applySellingRate(doc, rates)
	if doc["standard_rate"] != 25.5 {
		t.Fatalf("item rate = %v", doc["standard_rate"])
	}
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

func TestPullFlattenChildOntoParentTable(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SYNC_AGENT_HOME", home)

	dbPath := filepath.Join(home, "local.db")
	local, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer local.Close()
	if _, err := local.Exec(`CREATE TABLE invoices (
		name TEXT PRIMARY KEY,
		customer TEXT,
		first_item TEXT,
		modified TEXT
	)`); err != nil {
		t.Fatalf("create table: %v", err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/api/method/frappe.integrations.oauth2.get_token", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"access_token": "test-token"})
	})
	mux.HandleFunc("/api/resource/SalesInvoice", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"data": []map[string]any{{
			"name": "SINV-1", "customer": "CUST-1", "modified": "2026-06-01 10:00:00",
		}}})
	})
	mux.HandleFunc("/api/resource/SalesInvoice/", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"data": map[string]any{
			"name": "SINV-1", "customer": "CUST-1", "modified": "2026-06-01 10:00:00",
			"items": []any{
				map[string]any{"name": "row1", "item_code": "ITEM-A", "qty": 2},
			},
		}})
	})
	server := httptest.NewServer(mux)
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
		Name: "invoices", Doctype: "SalesInvoice", Table: "invoices",
		KeyColumn: "name", ModifiedColumn: "modified",
		Direction: config.DirectionPull, Enabled: true,
		Fields: []config.FieldMap{
			{DocField: "customer", Column: "customer"},
			{DocField: "modified", Column: "modified"},
			{ChildTable: "items", DocField: "item_code", Column: "first_item"},
		},
	}}); err != nil {
		t.Fatalf("save mappings: %v", err)
	}

	report, err := Run(context.Background(), store, config.DirectionPull)
	if err != nil {
		t.Fatalf("pull: %v", err)
	}
	if report.Results[0].Error != "" || report.Results[0].Written != 1 {
		t.Fatalf("unexpected report: %+v", report.Results[0])
	}
	var customer, firstItem string
	if err := local.QueryRow(`SELECT customer, first_item FROM invoices WHERE name = 'SINV-1'`).Scan(&customer, &firstItem); err != nil {
		t.Fatalf("read row: %v", err)
	}
	if customer != "CUST-1" || firstItem != "ITEM-A" {
		t.Fatalf("got customer=%q first_item=%q", customer, firstItem)
	}
}

func TestPullChildDoctypeSeparateTable(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SYNC_AGENT_HOME", home)

	dbPath := filepath.Join(home, "local.db")
	local, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer local.Close()
	if _, err := local.Exec(`CREATE TABLE invoice_items (
		name TEXT PRIMARY KEY,
		parent TEXT NOT NULL,
		item_code TEXT,
		modified TEXT
	)`); err != nil {
		t.Fatalf("create table: %v", err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/api/method/frappe.integrations.oauth2.get_token", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"access_token": "test-token"})
	})
	mux.HandleFunc("/api/resource/SalesInvoiceItem", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"data": []map[string]any{{
			"name": "row1", "parent": "SINV-1", "parenttype": "Sales Invoice", "parentfield": "items",
			"item_code": "ITEM-A", "modified": "2026-06-01 10:00:00",
		}}})
	})
	server := httptest.NewServer(mux)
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
		Name: "invoice-items", Doctype: "SalesInvoiceItem", Table: "invoice_items",
		KeyColumn: "name", ModifiedColumn: "modified",
		IsChild: true, ParentColumn: "parent",
		ParentType: "Sales Invoice", ParentField: "items",
		Direction: config.DirectionPull, Enabled: true,
		Fields: []config.FieldMap{
			{DocField: "item_code", Column: "item_code"},
			{DocField: "modified", Column: "modified"},
		},
	}}); err != nil {
		t.Fatalf("save mappings: %v", err)
	}

	report, err := Run(context.Background(), store, config.DirectionPull)
	if err != nil {
		t.Fatalf("pull: %v", err)
	}
	if report.Results[0].Error != "" || report.Results[0].Written != 1 {
		t.Fatalf("unexpected report: %+v", report.Results[0])
	}
	var parent, item string
	if err := local.QueryRow(`SELECT parent, item_code FROM invoice_items WHERE name = 'row1'`).Scan(&parent, &item); err != nil {
		t.Fatalf("read row: %v", err)
	}
	if parent != "SINV-1" || item != "ITEM-A" {
		t.Fatalf("got parent=%q item=%q", parent, item)
	}
}

func TestPushIncludesChildRows(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SYNC_AGENT_HOME", home)

	dbPath := filepath.Join(home, "local.db")
	local, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer local.Close()
	if _, err := local.Exec(`CREATE TABLE invoices (
		name TEXT PRIMARY KEY, party TEXT, date TEXT, modified TEXT)`); err != nil {
		t.Fatalf("create invoices: %v", err)
	}
	if _, err := local.Exec(`CREATE TABLE invoice_items (
		name TEXT PRIMARY KEY, parent TEXT, item TEXT, qty REAL, rate TEXT)`); err != nil {
		t.Fatalf("create items: %v", err)
	}
	if _, err := local.Exec(`INSERT INTO invoices VALUES ('SINV-1', 'Acme', '2026-09-04 20:01:52', '2026-09-04 20:02:00')`); err != nil {
		t.Fatalf("seed invoice: %v", err)
	}
	if _, err := local.Exec(`INSERT INTO invoice_items VALUES ('row1', 'SINV-1', 'ITEM-A', 1, '1500')`); err != nil {
		t.Fatalf("seed item: %v", err)
	}

	var posted map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "get_token") {
			writeJSON(w, map[string]any{"access_token": "test-token"})
			return
		}
		if r.Method == http.MethodGet {
			w.WriteHeader(http.StatusNotFound)
			writeJSON(w, map[string]any{"exception": "DoesNotExistError"})
			return
		}
		_ = json.NewDecoder(r.Body).Decode(&posted)
		writeJSON(w, map[string]any{"data": posted})
	}))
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
	if err := store.SaveMappings([]config.Mapping{
		{
			Name: "invoices", Doctype: "Sales Invoice", Table: "invoices",
			KeyColumn: "name", ModifiedColumn: "modified",
			Direction: config.DirectionPush, Enabled: true,
			Fields: []config.FieldMap{
				{DocField: "customer", Column: "party"},
				{DocField: "posting_date", Column: "date"},
				{DocField: "company", Default: "G2"},
			},
		},
		{
			Name: "invoice items", Doctype: "Sales Invoice Item", Table: "invoice_items",
			KeyColumn: "name", IsChild: true, ParentColumn: "parent",
			ParentType: "Sales Invoice", ParentField: "items",
			Direction: config.DirectionPush, Enabled: true,
			Fields: []config.FieldMap{
				{DocField: "item_code", Column: "item"},
				{DocField: "qty", Column: "qty"},
				{DocField: "rate", Column: "rate"},
			},
		},
	}); err != nil {
		t.Fatalf("save mappings: %v", err)
	}

	report, err := Run(context.Background(), store, config.DirectionPush)
	if err != nil {
		t.Fatalf("push: %v", err)
	}
	if report.Results[0].Error != "" || report.Results[0].Written != 1 {
		t.Fatalf("unexpected report: %+v", report.Results[0])
	}
	if posted["customer"] != "Acme" || posted["posting_date"] != "2026-09-04" || posted["company"] != "G2" {
		t.Fatalf("parent payload: %+v", posted)
	}
	if posted["sync_local_name"] != "SINV-1" {
		t.Fatalf("local document number was not pushed: %+v", posted)
	}
	items, _ := posted["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("expected one item line, got %+v", posted["items"])
	}
	line, _ := items[0].(map[string]any)
	if line["item_code"] != "ITEM-A" || line["rate"] != "1500" {
		t.Fatalf("item line: %+v", line)
	}
}

func TestPushUpdatesDocumentWithSameLocalNumber(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SYNC_AGENT_HOME", home)

	dbPath := filepath.Join(home, "local.db")
	local, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer local.Close()
	if _, err := local.Exec(`CREATE TABLE invoices (
		name TEXT PRIMARY KEY, party TEXT, modified TEXT)`); err != nil {
		t.Fatalf("create invoices: %v", err)
	}
	if _, err := local.Exec(`INSERT INTO invoices VALUES ('SINV-1', 'Acme', '2026-09-04 20:02:00')`); err != nil {
		t.Fatalf("seed invoice: %v", err)
	}

	var updated map[string]any
	created := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "get_token") {
			writeJSON(w, map[string]any{"access_token": "test-token"})
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/resource/Custom Field") {
			writeJSON(w, map[string]any{"data": map[string]any{"name": "Sales Invoice-sync_local_name"}})
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/resource/Sales Invoice":
			writeJSON(w, map[string]any{"data": []any{map[string]any{"name": "G2-SI-1"}}})
		case r.Method == http.MethodGet && r.URL.Path == "/api/resource/Sales Invoice/SINV-1":
			w.WriteHeader(http.StatusNotFound)
			writeJSON(w, map[string]any{"exception": "DoesNotExistError"})
		case r.Method == http.MethodGet && r.URL.Path == "/api/resource/Sales Invoice/G2-SI-1":
			writeJSON(w, map[string]any{"data": map[string]any{
				"name": "G2-SI-1", "modified": "2026-01-01 00:00:00",
			}})
		case r.Method == http.MethodPut && r.URL.Path == "/api/resource/Sales Invoice/G2-SI-1":
			_ = json.NewDecoder(r.Body).Decode(&updated)
			updated["name"] = "G2-SI-1"
			writeJSON(w, map[string]any{"data": updated})
		case r.Method == http.MethodPost:
			created = true
			w.WriteHeader(http.StatusInternalServerError)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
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
		Name: "invoices", Doctype: "Sales Invoice", Table: "invoices",
		KeyColumn: "name", ModifiedColumn: "modified",
		Direction: config.DirectionPush, Enabled: true,
		Fields: []config.FieldMap{{DocField: "customer", Column: "party"}},
	}}); err != nil {
		t.Fatalf("save mappings: %v", err)
	}

	report, err := Run(context.Background(), store, config.DirectionPush)
	if err != nil {
		t.Fatalf("push: %v", err)
	}
	if report.Results[0].Error != "" || report.Results[0].Written != 1 {
		t.Fatalf("unexpected report: %+v", report.Results[0])
	}
	if created {
		t.Fatal("push created a second document for the same local number")
	}
	if updated["sync_local_name"] != "SINV-1" || updated["customer"] != "Acme" {
		t.Fatalf("updated payload: %+v", updated)
	}
}

func TestPushOmitsNullFields(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SYNC_AGENT_HOME", home)

	dbPath := filepath.Join(home, "local.db")
	local, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer local.Close()
	if _, err := local.Exec(`CREATE TABLE customers (
		name TEXT PRIMARY KEY, customer_name TEXT, territory TEXT, modified TEXT)`); err != nil {
		t.Fatalf("create table: %v", err)
	}
	if _, err := local.Exec(`INSERT INTO customers VALUES ('CUST-1', 'Acme', NULL, '2026-07-01 10:00:00')`); err != nil {
		t.Fatalf("seed: %v", err)
	}

	site := &fakeSite{docs: map[string]map[string]any{
		"CUST-1": {"name": "CUST-1", "customer_name": "Old", "territory": "All", "modified": "2026-01-01 10:00:00"},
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
		Direction: config.DirectionPush, Enabled: true,
		Fields: []config.FieldMap{
			{DocField: "customer_name", Column: "customer_name"},
			{DocField: "territory", Column: "territory"},
		},
	}}); err != nil {
		t.Fatalf("save mappings: %v", err)
	}

	if _, err := Run(context.Background(), store, config.DirectionPush); err != nil {
		t.Fatalf("push: %v", err)
	}
	if len(site.written) == 0 {
		t.Fatal("expected a write")
	}
	if _, hasTerritory := site.written[0]["territory"]; hasTerritory {
		t.Fatalf("null territory must be omitted from push payload: %+v", site.written[0])
	}
	if site.written[0]["customer_name"] != "Acme" {
		t.Fatalf("expected customer_name Acme, got %v", site.written[0]["customer_name"])
	}
}

func TestPushSkipsOtherPartyRoles(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SYNC_AGENT_HOME", home)

	dbPath := filepath.Join(home, "local.db")
	local, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer local.Close()
	if _, err := local.Exec(`CREATE TABLE Party (
		name TEXT PRIMARY KEY, role TEXT, modified TEXT)`); err != nil {
		t.Fatalf("create table: %v", err)
	}
	if _, err := local.Exec(`INSERT INTO Party VALUES
		('New Party 02', 'Customer', '2026-09-04 20:02:32'),
		('New Supplier', 'Supplier', '2026-09-04 20:02:32')`); err != nil {
		t.Fatalf("seed: %v", err)
	}

	site := &fakeSite{docs: map[string]map[string]any{}}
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
		Name: "customers", Doctype: "Customer", Table: "Party",
		KeyColumn: "name", ModifiedColumn: "modified",
		LocalFilterColumn: "role", LocalFilterValue: "Customer",
		Direction: config.DirectionPush, Enabled: true,
		Fields: []config.FieldMap{{DocField: "customer_name", Column: "name"}},
	}}); err != nil {
		t.Fatalf("save mappings: %v", err)
	}

	report, err := Run(context.Background(), store, config.DirectionPush)
	if err != nil {
		t.Fatalf("push: %v", err)
	}
	if report.Results[0].Error != "" || report.Results[0].Read != 1 || report.Results[0].Written != 1 {
		t.Fatalf("unexpected report: %+v", report.Results[0])
	}
	if len(site.written) != 1 || site.written[0]["name"] != "New Party 02" {
		t.Fatalf("pushed rows: %+v", site.written)
	}
}
