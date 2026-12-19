// Package mapping builds mappings from ERPNext DocType metadata.
package mapping

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"

	"github.com/savad/sync-agent/internal/config"
	"github.com/savad/sync-agent/internal/erpnext"
)

// skipFieldtypes are layout / non-storage fields that should not be mapped.
var skipFieldtypes = map[string]bool{
	"Section Break": true, "Column Break": true, "Tab Break": true,
	"HTML": true, "Button": true, "Heading": true, "Fold": true,
	"Table": true, "Table MultiSelect": true,
	"Image": true,
}

var nonIdent = regexp.MustCompile(`[^A-Za-z0-9_]+`)

// TableNameFromDoctype turns an ERPNext DocType name into a local table name.
func TableNameFromDoctype(doctype string) string {
	name := strings.TrimSpace(doctype)
	name = strings.ReplaceAll(name, " ", "_")
	name = nonIdent.ReplaceAllString(name, "_")
	name = strings.Trim(name, "_")
	if name == "" {
		return "doctype"
	}
	if unicode.IsDigit(rune(name[0])) {
		name = "t_" + name
	}
	return name
}

// FromMeta builds a mapping from DocType meta. Columns are matched by
// fieldname; the local table must already exist.
func FromMeta(meta erpnext.DocTypeMeta, table string, parentType, parentField string) (config.Mapping, error) {
	if meta.Name == "" {
		return config.Mapping{}, fmt.Errorf("doctype name is required")
	}
	if table == "" {
		table = TableNameFromDoctype(meta.Name)
	}

	fields := []config.FieldMap{}
	seen := map[string]bool{}
	addField := func(docfield, fieldtype string) {
		if docfield == "" || skipFieldtypes[fieldtype] || seen[docfield] {
			return
		}
		seen[docfield] = true
		if docfield == "name" {
			return // key column covers name
		}
		fields = append(fields, config.FieldMap{DocField: docfield, Column: docfield})
	}

	for _, f := range meta.Fields {
		addField(f.Fieldname, f.Fieldtype)
	}
	if !seen["modified"] {
		fields = append(fields, config.FieldMap{DocField: "modified", Column: "modified"})
	}
	if len(fields) == 0 {
		fields = append(fields, config.FieldMap{DocField: "modified", Column: "modified"})
	}

	m := config.Mapping{
		Name:           strings.ReplaceAll(meta.Name, " ", "_"),
		Doctype:        meta.Name,
		Table:          table,
		KeyColumn:      "name",
		ModifiedColumn: "modified",
		IsChild:        meta.IsTable,
		Direction:      config.DirectionPull,
		Enabled:        true,
		Fields:         fields,
	}
	if meta.IsTable {
		m.ParentColumn = "parent"
		m.ParentType = parentType
		m.ParentField = parentField
	}
	return m, nil
}
