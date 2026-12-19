// Package config holds the agent settings, table mappings, sync watermarks and
// the last run report. Everything is stored as plain JSON under
// %APPDATA%\sync-agent (override with SYNC_AGENT_HOME).
package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// Auth modes supported when talking to ERPNext.
const (
	AuthClientCredentials = "client_credentials"
	AuthPassword          = "password"
	AuthAPIKey            = "api_key"
)

// Sync directions allowed for a mapping.
const (
	DirectionPull = "pull"
	DirectionPush = "push"
	DirectionBoth = "both"
)

// Supported local database engines.
const (
	EngineSQLite   = "sqlite"
	EngineMSSQL    = "mssql"
	EnginePostgres = "postgres"
)

// ERPNext describes how to reach and authenticate against the cloud site.
type ERPNext struct {
	BaseURL      string `json:"base_url"`
	AuthMode     string `json:"auth_mode"`
	ClientID     string `json:"client_id"`
	ClientSecret string `json:"client_secret"`
	Username     string `json:"username"`
	Password     string `json:"password"`
	APIKey       string `json:"api_key"`
	APISecret    string `json:"api_secret"`
}

// Database describes the local database connection.
type Database struct {
	Engine   string `json:"engine"`
	FilePath string `json:"file_path"`
	Host     string `json:"host"`
	Port     int    `json:"port"`
	Name     string `json:"name"`
	User     string `json:"user"`
	Password string `json:"password"`
	Options  string `json:"options"`
}

// Agent is the top level settings document (agent.json).
type Agent struct {
	ERPNext  ERPNext  `json:"erpnext"`
	Database Database `json:"database"`
	UIPort   int      `json:"ui_port"`
}

// FieldMap links one ERPNext docfield to one local column.
// For child fields on a parent mapping, set ChildTable to the parent
// Table fieldname (e.g. "items") and DocField to the child column
// (e.g. "item_code"). Leave ChildTable empty for parent DocType fields.
type FieldMap struct {
	ChildTable string `json:"child_table,omitempty"`
	DocField   string `json:"docfield"`
	Column     string `json:"column"`
	// Default is written when the ERPNext value is missing or blank.
	// Use it for local NOT NULL columns that ERPNext does not have.
	Default string `json:"default,omitempty"`
	// ChildIndex selects which child row to flatten onto the same local
	// table as the parent (0 = first row). Ignored for separate-table
	// child DocType mappings.
	ChildIndex int `json:"child_index,omitempty"`
}

// Mapping links one DocType to one local table.
// Child DocTypes (istable) may use a separate local table or the same
// table as the parent; set ParentColumn for the local parent link column.
type Mapping struct {
	Name string `json:"name"`
	// Doctype is the ERPNext DocType, Table the local table.
	Doctype string `json:"doctype"`
	Table   string `json:"table"`
	// KeyColumn stores the ERPNext document name on the local side.
	KeyColumn string `json:"key_column"`
	// ModifiedColumn is the local timestamp column used as the push
	// watermark and for last-write-wins comparisons. Optional.
	ModifiedColumn string `json:"modified_column"`
	// IsChild is true when Doctype is a child table DocType.
	IsChild bool `json:"is_child"`
	// ParentColumn local column that stores ERPNext "parent" (child rows).
	ParentColumn string `json:"parent_column"`
	// ParentType / ParentField are required on push for child rows.
	ParentType  string `json:"parent_type"`
	ParentField string `json:"parent_field"`
	// LocalFilterColumn and LocalFilterValue limit which local rows this
	// mapping owns. Frappe Books customers are Party rows with role Customer,
	// and suppliers are Party rows with role Supplier.
	LocalFilterColumn string     `json:"local_filter_column,omitempty"`
	LocalFilterValue  string     `json:"local_filter_value,omitempty"`
	Direction         string     `json:"direction"`
	Enabled           bool       `json:"enabled"`
	Fields            []FieldMap `json:"fields"`
}

// LocalMatch is the column and value that identify which local rows this
// mapping owns. Customers are Party rows with role Customer. Suppliers are
// Party rows with role Supplier. A saved filter overrides that default.
func (m Mapping) LocalMatch() (string, string) {
	if m.LocalFilterColumn != "" || m.LocalFilterValue != "" {
		return m.LocalFilterColumn, m.LocalFilterValue
	}
	if strings.EqualFold(m.Table, "Party") {
		switch m.Doctype {
		case "Customer":
			return "role", "Customer"
		case "Supplier":
			return "role", "Supplier"
		}
	}
	return "", ""
}

// AllowsPull reports whether the mapping takes part in pull runs.
func (m Mapping) AllowsPull() bool {
	return m.Direction == DirectionPull || m.Direction == DirectionBoth
}

// AllowsPush reports whether the mapping takes part in push runs.
func (m Mapping) AllowsPush() bool {
	return m.Direction == DirectionPush || m.Direction == DirectionBoth
}

// Validate checks a mapping has the minimum needed to run.
func (m Mapping) Validate() error {
	switch {
	case m.Name == "":
		return fmt.Errorf("mapping name is required")
	case m.Doctype == "":
		return fmt.Errorf("mapping %q: doctype is required", m.Name)
	case m.Table == "":
		return fmt.Errorf("mapping %q: table is required", m.Name)
	case m.KeyColumn == "":
		return fmt.Errorf("mapping %q: key column is required", m.Name)
	case len(m.Fields) == 0:
		return fmt.Errorf("mapping %q: at least one field map is required", m.Name)
	}
	switch m.Direction {
	case DirectionPull, DirectionPush, DirectionBoth:
	default:
		return fmt.Errorf("mapping %q: direction must be pull, push or both", m.Name)
	}
	for _, f := range m.Fields {
		if f.DocField == "" && f.Default == "" {
			return fmt.Errorf("mapping %q: each field map needs a docfield or a default", m.Name)
		}
		if f.Column == "" && f.Default == "" {
			return fmt.Errorf("mapping %q: each field map needs a column or a default", m.Name)
		}
	}
	if (m.LocalFilterColumn == "") != (m.LocalFilterValue == "") {
		return fmt.Errorf("mapping %q: match column and match value must both be set", m.Name)
	}
	if m.IsChild {
		if m.ParentColumn == "" {
			return fmt.Errorf("mapping %q: parent column is required for child DocTypes", m.Name)
		}
		if m.AllowsPush() && (m.ParentType == "" || m.ParentField == "") {
			return fmt.Errorf("mapping %q: parent type and parent field are required to push child rows", m.Name)
		}
	}
	return nil
}

// Watermark remembers how far each direction has synced for one mapping.
type Watermark struct {
	Pull string `json:"pull"`
	Push string `json:"push"`
}

// MappingResult is the per mapping outcome of a sync run.
type MappingResult struct {
	Mapping   string   `json:"mapping"`
	Doctype   string   `json:"doctype"`
	Table     string   `json:"table"`
	Read      int      `json:"read"`
	Written   int      `json:"written"`
	Skipped   int      `json:"skipped"`
	Error     string   `json:"error"`
	Watermark string   `json:"watermark"`
	Records   []string `json:"records,omitempty"`
}

// RunReport is the summary of one pull or one push.
type RunReport struct {
	Direction string          `json:"direction"`
	StartedAt string          `json:"started_at"`
	Duration  string          `json:"duration"`
	Results   []MappingResult `json:"results"`
	Error     string          `json:"error"`
}

// RunHistory keeps the latest pull and the latest push so one does not erase the other.
type RunHistory struct {
	Pull RunReport `json:"pull"`
	Push RunReport `json:"push"`
}

// Store reads and writes the JSON documents in the agent data directory.
type Store struct {
	dir string
	mu  sync.Mutex
}

// NewStore resolves the data directory, creating it when missing.
func NewStore() (*Store, error) {
	dir := os.Getenv("SYNC_AGENT_HOME")
	if dir == "" {
		base, err := os.UserConfigDir()
		if err != nil {
			return nil, fmt.Errorf("resolve config dir: %w", err)
		}
		dir = filepath.Join(base, "sync-agent")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("create %s: %w", dir, err)
	}
	return &Store{dir: dir}, nil
}

// Dir returns the directory holding the JSON documents.
func (s *Store) Dir() string { return s.dir }

// Agent loads agent.json, returning defaults when it does not exist yet.
func (s *Store) Agent() (Agent, error) {
	a := Agent{
		ERPNext:  ERPNext{AuthMode: AuthClientCredentials},
		Database: Database{Engine: EngineSQLite},
		UIPort:   8765,
	}
	if err := s.read("agent.json", &a); err != nil {
		return a, err
	}
	if a.ERPNext.AuthMode == "" {
		a.ERPNext.AuthMode = AuthClientCredentials
	}
	if a.UIPort == 0 {
		a.UIPort = 8765
	}
	return a, nil
}

// SaveAgent writes agent.json.
func (s *Store) SaveAgent(a Agent) error { return s.write("agent.json", a) }

// Mappings loads mappings.json.
func (s *Store) Mappings() ([]Mapping, error) {
	var m []Mapping
	if err := s.read("mappings.json", &m); err != nil {
		return nil, err
	}
	return m, nil
}

// SaveMappings writes mappings.json after validating every entry.
func (s *Store) SaveMappings(m []Mapping) error {
	seen := map[string]bool{}
	for _, one := range m {
		if err := one.Validate(); err != nil {
			return err
		}
		if seen[one.Name] {
			return fmt.Errorf("duplicate mapping name %q", one.Name)
		}
		seen[one.Name] = true
	}
	if m == nil {
		m = []Mapping{}
	}
	return s.write("mappings.json", m)
}

// Watermarks loads watermarks.json keyed by mapping name.
func (s *Store) Watermarks() (map[string]Watermark, error) {
	w := map[string]Watermark{}
	if err := s.read("watermarks.json", &w); err != nil {
		return nil, err
	}
	return w, nil
}

// SaveWatermarks writes watermarks.json.
func (s *Store) SaveWatermarks(w map[string]Watermark) error {
	return s.write("watermarks.json", w)
}

// RunHistory loads the latest pull and push. An older lastrun.json that stored
// only one report is kept on the matching side.
func (s *Store) RunHistory() (RunHistory, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loadHistory()
}

func (s *Store) loadHistory() (RunHistory, error) {
	data, err := os.ReadFile(filepath.Join(s.dir, "lastrun.json"))
	if os.IsNotExist(err) || len(data) == 0 {
		return RunHistory{}, nil
	}
	if err != nil {
		return RunHistory{}, fmt.Errorf("read lastrun.json: %w", err)
	}
	var hist RunHistory
	if err := json.Unmarshal(data, &hist); err != nil {
		return RunHistory{}, fmt.Errorf("parse lastrun.json: %w", err)
	}
	if hist.Pull.Direction == "" && hist.Push.Direction == "" {
		var single RunReport
		if err := json.Unmarshal(data, &single); err != nil {
			return RunHistory{}, fmt.Errorf("parse lastrun.json: %w", err)
		}
		switch single.Direction {
		case DirectionPull:
			hist.Pull = single
		case DirectionPush:
			hist.Push = single
		}
	}
	return hist, nil
}

// SaveLastRun stores this report as the latest pull or the latest push.
func (s *Store) SaveLastRun(r RunReport) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	hist, err := s.loadHistory()
	if err != nil {
		return err
	}
	switch r.Direction {
	case DirectionPull:
		hist.Pull = r
	case DirectionPush:
		hist.Push = r
	default:
		return fmt.Errorf("direction must be pull or push")
	}
	return s.writeUnlocked("lastrun.json", hist)
}

func (s *Store) read(name string, into any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	data, err := os.ReadFile(filepath.Join(s.dir, name))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read %s: %w", name, err)
	}
	if len(data) == 0 {
		return nil
	}
	if err := json.Unmarshal(data, into); err != nil {
		return fmt.Errorf("parse %s: %w", name, err)
	}
	return nil
}

func (s *Store) write(name string, value any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.writeUnlocked(name, value)
}

func (s *Store) writeUnlocked(name string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return fmt.Errorf("encode %s: %w", name, err)
	}
	final := filepath.Join(s.dir, name)
	tmp := final + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return fmt.Errorf("write %s: %w", name, err)
	}
	if err := os.Rename(tmp, final); err != nil {
		return fmt.Errorf("replace %s: %w", name, err)
	}
	return nil
}
