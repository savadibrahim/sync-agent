package mapping

import (
	"testing"

	"github.com/savad/sync-agent/internal/erpnext"
)

func TestTableNameFromDoctype(t *testing.T) {
	cases := map[string]string{
		"Item":               "Item",
		"Sales Invoice":      "Sales_Invoice",
		"Sales Invoice Item": "Sales_Invoice_Item",
		"  Hello!!World  ":   "Hello_World",
	}
	for in, want := range cases {
		if got := TableNameFromDoctype(in); got != want {
			t.Fatalf("%q -> %q, want %q", in, got, want)
		}
	}
}

func TestFromMetaParent(t *testing.T) {
	meta := erpnext.DocTypeMeta{
		Name: "Item",
		Fields: []erpnext.Field{
			{Fieldname: "name", Fieldtype: "Data"},
			{Fieldname: "item_name", Fieldtype: "Data"},
			{Fieldname: "modified", Fieldtype: "Datetime"},
			{Fieldname: "standard_rate", Fieldtype: "Currency"},
		},
	}
	m, err := FromMeta(meta, "", "", "")
	if err != nil {
		t.Fatalf("FromMeta: %v", err)
	}
	if m.Table != "Item" || m.KeyColumn != "name" || m.ModifiedColumn != "modified" {
		t.Fatalf("unexpected mapping: %+v", m)
	}
	if m.IsChild {
		t.Fatal("Item should not be child")
	}
	foundRate := false
	for _, f := range m.Fields {
		if f.DocField == "standard_rate" && f.Column == "standard_rate" {
			foundRate = true
		}
		if f.DocField == "name" {
			t.Fatal("name should not be a field map; it is the key column")
		}
	}
	if !foundRate {
		t.Fatal("expected standard_rate field map")
	}
}

func TestFromMetaChild(t *testing.T) {
	meta := erpnext.DocTypeMeta{
		Name:    "Sales Invoice Item",
		IsTable: true,
		Fields: []erpnext.Field{
			{Fieldname: "name", Fieldtype: "Data"},
			{Fieldname: "item_code", Fieldtype: "Link"},
			{Fieldname: "parent", Fieldtype: "Data"},
			{Fieldname: "modified", Fieldtype: "Datetime"},
		},
	}
	m, err := FromMeta(meta, "", "Sales Invoice", "items")
	if err != nil {
		t.Fatalf("FromMeta: %v", err)
	}
	if !m.IsChild || m.ParentColumn != "parent" || m.ParentType != "Sales Invoice" || m.ParentField != "items" {
		t.Fatalf("unexpected child mapping: %+v", m)
	}
	if m.Table != "Sales_Invoice_Item" {
		t.Fatalf("table name: %s", m.Table)
	}
}
