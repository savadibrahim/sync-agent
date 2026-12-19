// Package ui serves the local setup screen and its JSON API.
package ui

import (
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"sync"
	"time"

	"github.com/savad/sync-agent/internal/config"
	"github.com/savad/sync-agent/internal/db"
	"github.com/savad/sync-agent/internal/erpnext"
	metamap "github.com/savad/sync-agent/internal/mapping"
	syncengine "github.com/savad/sync-agent/internal/sync"
)

//go:embed assets/*
var assets embed.FS

// Server owns the HTTP handlers for the setup screen.
type Server struct {
	store *config.Store

	// runLock keeps pull and push runs from overlapping.
	runLock sync.Mutex
	running bool
}

// NewServer builds a server backed by the given store.
func NewServer(store *config.Store) *Server {
	return &Server{store: store}
}

// Handler returns the mux serving the UI and the API.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/", http.FileServer(http.FS(staticFiles())))
	mux.HandleFunc("/api/state", s.handleState)
	mux.HandleFunc("/api/agent", s.handleSaveAgent)
	mux.HandleFunc("/api/test/erpnext", s.handleTestERPNext)
	mux.HandleFunc("/api/test/db", s.handleTestDB)
	mux.HandleFunc("/api/erpnext/doctypes", s.handleDoctypes)
	mux.HandleFunc("/api/erpnext/fields", s.handleDocFields)
	mux.HandleFunc("/api/db/tables", s.handleTables)
	mux.HandleFunc("/api/db/columns", s.handleColumns)
	mux.HandleFunc("/api/mappings", s.handleMappings)
	mux.HandleFunc("/api/meta/ensure", s.handleEnsureFromMeta)
	mux.HandleFunc("/api/sync/pull", s.handleSync(config.DirectionPull))
	mux.HandleFunc("/api/sync/push", s.handleSync(config.DirectionPush))
	return mux
}

func (s *Server) handleState(w http.ResponseWriter, r *http.Request) {
	agent, err := s.store.Agent()
	if err != nil {
		fail(w, http.StatusInternalServerError, err)
		return
	}
	mappings, err := s.store.Mappings()
	if err != nil {
		fail(w, http.StatusInternalServerError, err)
		return
	}
	runs, err := s.store.RunHistory()
	if err != nil {
		fail(w, http.StatusInternalServerError, err)
		return
	}
	if mappings == nil {
		mappings = []config.Mapping{}
	}
	send(w, map[string]any{
		"ok":         true,
		"agent":      agent,
		"mappings":   mappings,
		"runs":       runs,
		"local_rows": s.localRows(r.Context(), agent, mappings),
		"config_dir": s.store.Dir(),
		"running":    s.isRunning(),
	})
}

func (s *Server) handleSaveAgent(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		fail(w, http.StatusMethodNotAllowed, fmt.Errorf("use POST"))
		return
	}
	var agent config.Agent
	if err := json.NewDecoder(r.Body).Decode(&agent); err != nil {
		fail(w, http.StatusBadRequest, fmt.Errorf("invalid settings payload: %w", err))
		return
	}
	current, err := s.store.Agent()
	if err != nil {
		fail(w, http.StatusInternalServerError, err)
		return
	}
	if agent.UIPort == 0 {
		agent.UIPort = current.UIPort
	}
	if err := s.store.SaveAgent(agent); err != nil {
		fail(w, http.StatusInternalServerError, err)
		return
	}
	send(w, map[string]any{"ok": true, "agent": agent})
}

func (s *Server) handleTestERPNext(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		fail(w, http.StatusMethodNotAllowed, fmt.Errorf("use POST"))
		return
	}
	settings, err := s.erpnextSettings(r)
	if err != nil {
		fail(w, http.StatusBadRequest, err)
		return
	}
	client, err := erpnext.New(settings)
	if err != nil {
		fail(w, http.StatusBadRequest, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	user, err := client.Test(ctx)
	if err != nil {
		fail(w, http.StatusBadGateway, err)
		return
	}
	send(w, map[string]any{"ok": true, "message": "Connected as " + user})
}

func (s *Server) handleTestDB(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		fail(w, http.StatusMethodNotAllowed, fmt.Errorf("use POST"))
		return
	}
	settings, err := s.databaseSettings(r)
	if err != nil {
		fail(w, http.StatusBadRequest, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	adapter, err := db.Open(ctx, settings)
	if err != nil {
		fail(w, http.StatusBadGateway, err)
		return
	}
	defer adapter.Close()
	tables, err := adapter.ListTables(ctx)
	if err != nil {
		fail(w, http.StatusBadGateway, err)
		return
	}
	send(w, map[string]any{
		"ok":      true,
		"message": fmt.Sprintf("Connected to %s, %d tables visible", settings.Engine, len(tables)),
	})
}

func (s *Server) handleDoctypes(w http.ResponseWriter, r *http.Request) {
	client, err := s.client()
	if err != nil {
		fail(w, http.StatusBadRequest, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	doctypes, err := client.Doctypes(ctx)
	if err != nil {
		fail(w, http.StatusBadGateway, err)
		return
	}
	send(w, map[string]any{"ok": true, "doctypes": doctypes})
}

func (s *Server) handleDocFields(w http.ResponseWriter, r *http.Request) {
	doctype := r.URL.Query().Get("doctype")
	if doctype == "" {
		fail(w, http.StatusBadRequest, fmt.Errorf("doctype is required"))
		return
	}
	client, err := s.client()
	if err != nil {
		fail(w, http.StatusBadRequest, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	meta, err := client.Meta(ctx, doctype)
	if err != nil {
		fail(w, http.StatusBadGateway, err)
		return
	}
	send(w, map[string]any{
		"ok":           true,
		"fields":       meta.Fields,
		"child_tables": meta.ChildTables,
		"istable":      meta.IsTable,
		"name":         meta.Name,
	})
}

func (s *Server) handleTables(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	adapter, err := s.adapter(ctx)
	if err != nil {
		fail(w, http.StatusBadGateway, err)
		return
	}
	defer adapter.Close()
	tables, err := adapter.ListTables(ctx)
	if err != nil {
		fail(w, http.StatusBadGateway, err)
		return
	}
	send(w, map[string]any{"ok": true, "tables": tables})
}

func (s *Server) handleColumns(w http.ResponseWriter, r *http.Request) {
	table := r.URL.Query().Get("table")
	if table == "" {
		fail(w, http.StatusBadRequest, fmt.Errorf("table is required"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	adapter, err := s.adapter(ctx)
	if err != nil {
		fail(w, http.StatusBadGateway, err)
		return
	}
	defer adapter.Close()
	columns, err := adapter.ListColumns(ctx, table)
	if err != nil {
		fail(w, http.StatusBadGateway, err)
		return
	}
	send(w, map[string]any{"ok": true, "columns": columns})
}

func (s *Server) handleMappings(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		mappings, err := s.store.Mappings()
		if err != nil {
			fail(w, http.StatusInternalServerError, err)
			return
		}
		if mappings == nil {
			mappings = []config.Mapping{}
		}
		send(w, map[string]any{"ok": true, "mappings": mappings})
	case http.MethodPost:
		var mappings []config.Mapping
		if err := json.NewDecoder(r.Body).Decode(&mappings); err != nil {
			fail(w, http.StatusBadRequest, fmt.Errorf("invalid mappings payload: %w", err))
			return
		}
		if err := s.store.SaveMappings(mappings); err != nil {
			fail(w, http.StatusBadRequest, err)
			return
		}
		send(w, map[string]any{"ok": true, "mappings": mappings})
	default:
		fail(w, http.StatusMethodNotAllowed, fmt.Errorf("use GET or POST"))
	}
}

// handleEnsureFromMeta builds mappings from DocType metadata (fieldname =
// column) and merges them into the store. Local tables are not created.
func (s *Server) handleEnsureFromMeta(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		fail(w, http.StatusMethodNotAllowed, fmt.Errorf("use POST"))
		return
	}
	var req struct {
		Doctype            string `json:"doctype"`
		Table              string `json:"table"`
		ParentType         string `json:"parent_type"`
		ParentField        string `json:"parent_field"`
		IncludeChildTables bool   `json:"include_child_tables"`
		Direction          string `json:"direction"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		fail(w, http.StatusBadRequest, fmt.Errorf("invalid payload: %w", err))
		return
	}
	if req.Doctype == "" {
		fail(w, http.StatusBadRequest, fmt.Errorf("doctype is required"))
		return
	}

	client, err := s.client()
	if err != nil {
		fail(w, http.StatusBadRequest, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 120*time.Second)
	defer cancel()

	meta, err := client.Meta(ctx, req.Doctype)
	if err != nil {
		fail(w, http.StatusBadGateway, err)
		return
	}

	type mapped struct {
		Mapping config.Mapping `json:"mapping"`
		Table   string         `json:"table"`
		Fields  int            `json:"fields"`
	}
	var created []mapped

	mapOne := func(m erpnext.DocTypeMeta, table, parentType, parentField string) error {
		built, err := metamap.FromMeta(m, table, parentType, parentField)
		if err != nil {
			return err
		}
		if req.Direction != "" {
			built.Direction = req.Direction
		}
		created = append(created, mapped{Mapping: built, Table: built.Table, Fields: len(built.Fields)})
		return nil
	}

	if err := mapOne(meta, req.Table, req.ParentType, req.ParentField); err != nil {
		fail(w, http.StatusBadRequest, err)
		return
	}

	if req.IncludeChildTables {
		for _, child := range meta.ChildTables {
			if child.Options == "" {
				continue
			}
			childMeta, err := client.Meta(ctx, child.Options)
			if err != nil {
				fail(w, http.StatusBadGateway, fmt.Errorf("child %s: %w", child.Options, err))
				return
			}
			if err := mapOne(childMeta, "", meta.Name, child.Fieldname); err != nil {
				fail(w, http.StatusBadRequest, fmt.Errorf("child %s: %w", child.Options, err))
				return
			}
		}
	}

	existing, err := s.store.Mappings()
	if err != nil {
		fail(w, http.StatusInternalServerError, err)
		return
	}
	byName := map[string]int{}
	for i, m := range existing {
		byName[m.Name] = i
	}
	for _, one := range created {
		if i, ok := byName[one.Mapping.Name]; ok {
			existing[i] = one.Mapping
		} else {
			existing = append(existing, one.Mapping)
			byName[one.Mapping.Name] = len(existing) - 1
		}
	}
	if err := s.store.SaveMappings(existing); err != nil {
		fail(w, http.StatusBadRequest, err)
		return
	}

	send(w, map[string]any{
		"ok":       true,
		"created":  created,
		"mappings": existing,
		"message":  fmt.Sprintf("Mapped %d DocType(s) from metadata (fieldname = column)", len(created)),
	})
}

func (s *Server) handleSync(direction string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			fail(w, http.StatusMethodNotAllowed, fmt.Errorf("use POST"))
			return
		}
		if !s.beginRun() {
			fail(w, http.StatusConflict, fmt.Errorf("a sync run is already in progress"))
			return
		}
		defer s.endRun()

		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Minute)
		defer cancel()
		report, err := syncengine.Run(ctx, s.store, direction)
		runs, histErr := s.store.RunHistory()
		if histErr != nil && err == nil {
			err = histErr
		}
		agent, agentErr := s.store.Agent()
		mappings, mapErr := s.store.Mappings()
		var rows []localRow
		if agentErr == nil && mapErr == nil {
			rows = s.localRows(r.Context(), agent, mappings)
		}
		if err != nil {
			send(w, map[string]any{"ok": false, "error": err.Error(), "last_run": report, "runs": runs, "local_rows": rows})
			return
		}
		send(w, map[string]any{"ok": true, "last_run": report, "runs": runs, "local_rows": rows})
	}
}

type localRow struct {
	Mapping string   `json:"mapping"`
	Doctype string   `json:"doctype"`
	Table   string   `json:"table"`
	Match   string   `json:"match"`
	Count   int      `json:"count"`
	Names   []string `json:"names"`
}

func (s *Server) localRows(ctx context.Context, agent config.Agent, mappings []config.Mapping) []localRow {
	if agent.Database.Engine == "" {
		return nil
	}
	adapter, err := db.Open(ctx, agent.Database)
	if err != nil {
		return nil
	}
	defer adapter.Close()
	out := []localRow{}
	for _, m := range mappings {
		if !m.Enabled || m.IsChild || m.Table == "" || m.KeyColumn == "" {
			continue
		}
		column, value := m.LocalMatch()
		if column == "" {
			continue
		}
		names, total, err := adapter.ListKeys(ctx, m.Table, m.KeyColumn, column, value, 80)
		if err != nil {
			continue
		}
		match := ""
		if column != "" {
			match = column + " = " + value
		}
		out = append(out, localRow{
			Mapping: m.Name,
			Doctype: m.Doctype,
			Table:   m.Table,
			Match:   match,
			Count:   total,
			Names:   names,
		})
	}
	return out
}

// erpnextSettings uses the posted settings when present, otherwise the saved ones.
func (s *Server) erpnextSettings(r *http.Request) (config.ERPNext, error) {
	var posted config.ERPNext
	if err := json.NewDecoder(r.Body).Decode(&posted); err == nil && posted.BaseURL != "" {
		return posted, nil
	}
	agent, err := s.store.Agent()
	if err != nil {
		return config.ERPNext{}, err
	}
	return agent.ERPNext, nil
}

func (s *Server) databaseSettings(r *http.Request) (config.Database, error) {
	var posted config.Database
	if err := json.NewDecoder(r.Body).Decode(&posted); err == nil && posted.Engine != "" {
		return posted, nil
	}
	agent, err := s.store.Agent()
	if err != nil {
		return config.Database{}, err
	}
	return agent.Database, nil
}

func (s *Server) client() (*erpnext.Client, error) {
	agent, err := s.store.Agent()
	if err != nil {
		return nil, err
	}
	return erpnext.New(agent.ERPNext)
}

func (s *Server) adapter(ctx context.Context) (*db.Adapter, error) {
	agent, err := s.store.Agent()
	if err != nil {
		return nil, err
	}
	return db.Open(ctx, agent.Database)
}

func (s *Server) beginRun() bool {
	s.runLock.Lock()
	defer s.runLock.Unlock()
	if s.running {
		return false
	}
	s.running = true
	return true
}

func (s *Server) endRun() {
	s.runLock.Lock()
	s.running = false
	s.runLock.Unlock()
}

func (s *Server) isRunning() bool {
	s.runLock.Lock()
	defer s.runLock.Unlock()
	return s.running
}

// staticFiles exposes the embedded assets directory at the root path.
func staticFiles() fs.FS {
	sub, err := fs.Sub(assets, "assets")
	if err != nil {
		panic(err)
	}
	return sub
}

func send(w http.ResponseWriter, payload map[string]any) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(payload); err != nil {
		log.Printf("write response: %v", err)
	}
}

func fail(w http.ResponseWriter, status int, err error) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if encodeErr := json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": err.Error()}); encodeErr != nil {
		log.Printf("write error response: %v", encodeErr)
	}
}
