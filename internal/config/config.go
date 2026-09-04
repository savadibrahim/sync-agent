// Package config holds the agent settings, table mappings, sync watermarks and
// the last run report. Everything is stored as plain JSON under
// %APPDATA%\sync-agent (override with SYNC_AGENT_HOME).
package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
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
type FieldMap struct {
	DocField string `json:"docfield"`
	Column   string `json:"column"`
}

// Mapping links one DocType to one local table.
type Mapping struct {
	Name string `json:"name"`
	// Doctype is the ERPNext DocType, Table the local table.
	Doctype string `json:"doctype"`
	Table   string `json:"table"`
	// KeyColumn stores the ERPNext document name on the local side.
	KeyColumn string `json:"key_column"`
	// ModifiedColumn is the local timestamp column used as the push
	// watermark and for last-write-wins comparisons. Optional.
	ModifiedColumn string     `json:"modified_column"`
	Direction      string     `json:"direction"`
	Enabled        bool       `json:"enabled"`
	Fields         []FieldMap `json:"fields"`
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
		if f.DocField == "" || f.Column == "" {
			return fmt.Errorf("mapping %q: field maps need both a docfield and a column", m.Name)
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
	Mapping   string `json:"mapping"`
	Doctype   string `json:"doctype"`
	Table     string `json:"table"`
	Read      int    `json:"read"`
	Written   int    `json:"written"`
	Skipped   int    `json:"skipped"`
	Error     string `json:"error"`
	Watermark string `json:"watermark"`
}

// RunReport is the summary of the last pull or push (lastrun.json).
type RunReport struct {
	Direction string          `json:"direction"`
	StartedAt string          `json:"started_at"`
	Duration  string          `json:"duration"`
	Results   []MappingResult `json:"results"`
	Error     string          `json:"error"`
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

// LastRun loads lastrun.json.
func (s *Store) LastRun() (RunReport, error) {
	var r RunReport
	err := s.read("lastrun.json", &r)
	return r, err
}

// SaveLastRun writes lastrun.json.
func (s *Store) SaveLastRun(r RunReport) error { return s.write("lastrun.json", r) }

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
