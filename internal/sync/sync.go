// Package sync runs the manual pull and push jobs over the enabled mappings.
package sync

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/savad/sync-agent/internal/config"
	"github.com/savad/sync-agent/internal/db"
	"github.com/savad/sync-agent/internal/erpnext"
)

// pageSize is how many records are moved per round trip.
const pageSize = 200

// serverManaged fields are owned by ERPNext and never sent on a push.
var serverManaged = map[string]bool{
	"name":        true,
	"owner":       true,
	"creation":    true,
	"modified":    true,
	"modified_by": true,
	"docstatus":   true,
	"idx":         true,
}

// Run executes a pull or push over every enabled mapping that allows the
// direction, then stores the watermarks and the run report.
func Run(ctx context.Context, store *config.Store, direction string) (config.RunReport, error) {
	if direction != config.DirectionPull && direction != config.DirectionPush {
		return config.RunReport{}, fmt.Errorf("direction must be pull or push")
	}
	started := time.Now()
	report := config.RunReport{
		Direction: direction,
		StartedAt: started.Format(time.RFC3339),
		Results:   []config.MappingResult{},
	}

	agent, err := store.Agent()
	if err != nil {
		return report, err
	}
	mappings, err := store.Mappings()
	if err != nil {
		return report, err
	}
	watermarks, err := store.Watermarks()
	if err != nil {
		return report, err
	}

	selected := make([]config.Mapping, 0, len(mappings))
	for _, m := range mappings {
		if !m.Enabled {
			continue
		}
		if direction == config.DirectionPull && m.AllowsPull() {
			selected = append(selected, m)
		}
		if direction == config.DirectionPush && m.AllowsPush() {
			selected = append(selected, m)
		}
	}
	// Parents first so child rows can reference an existing parent locally.
	sortMappingsParentsFirst(selected)
	if len(selected) == 0 {
		report.Duration = time.Since(started).Round(time.Millisecond).String()
		report.Error = "no enabled mappings allow this direction"
		return report, store.SaveLastRun(report)
	}

	client, err := erpnext.New(agent.ERPNext)
	if err != nil {
		return report, err
	}
	local, err := db.Open(ctx, agent.Database)
	if err != nil {
		return report, err
	}
	defer local.Close()

	for _, m := range selected {
		result := config.MappingResult{Mapping: m.Name, Doctype: m.Doctype, Table: m.Table}
		mark := watermarks[m.Name]
		var (
			next   string
			runErr error
		)
		if direction == config.DirectionPull {
			next, runErr = pull(ctx, client, local, m, mark.Pull, &result)
		} else {
			next, runErr = push(ctx, client, local, selected, m, mark.Push, &result)
		}
		if runErr != nil {
			result.Error = runErr.Error()
		} else if next != "" {
			if direction == config.DirectionPull {
				mark.Pull = next
			} else {
				mark.Push = next
			}
			watermarks[m.Name] = mark
		}
		if direction == config.DirectionPull {
			result.Watermark = mark.Pull
		} else {
			result.Watermark = mark.Push
		}
		report.Results = append(report.Results, result)
	}

	if err := store.SaveWatermarks(watermarks); err != nil {
		report.Error = err.Error()
	}
	report.Duration = time.Since(started).Round(time.Millisecond).String()
	if err := store.SaveLastRun(report); err != nil {
		return report, err
	}
	return report, nil
}

func sortMappingsParentsFirst(mappings []config.Mapping) {
	for i := 0; i < len(mappings); i++ {
		for j := i + 1; j < len(mappings); j++ {
			if mappings[i].IsChild && !mappings[j].IsChild {
				mappings[i], mappings[j] = mappings[j], mappings[i]
			}
		}
	}
}

// pull copies documents changed since the watermark into the local table and
// returns the new watermark.
func pull(ctx context.Context, client *erpnext.Client, local *db.Adapter, m config.Mapping, since string, result *config.MappingResult) (string, error) {
	needsChildren := hasChildFieldMaps(m)
	fields := docFields(m)
	var selling map[string]float64
	if m.Doctype == "Item" && mapsDocField(m, "standard_rate") {
		loaded, err := sellingRates(ctx, client)
		if err != nil {
			return since, err
		}
		selling = loaded
	}
	watermark := since
	offset := 0
	for {
		docs, err := client.ListChanged(ctx, m.Doctype, fields, since, offset, pageSize)
		if err != nil {
			return watermark, err
		}
		if len(docs) == 0 {
			break
		}
		result.Read += len(docs)
		for _, doc := range docs {
			name, _ := doc["name"].(string)
			if name == "" {
				result.Skipped++
				continue
			}
			cloudModified, _ := doc["modified"].(string)
			if m.ModifiedColumn != "" && localIsNewer(ctx, local, m, name, cloudModified) {
				result.Skipped++
				watermark = later(watermark, cloudModified)
				continue
			}
			full := doc
			applySellingRate(full, selling)
			if needsChildren {
				loaded, found, err := client.Get(ctx, m.Doctype, name)
				if err != nil {
					return watermark, err
				}
				if found {
					full = loaded
				}
			}
			row, err := buildLocalRow(m, full)
			if err != nil {
				return watermark, err
			}
			matchColumn, matchValue := partyMatch(m)
			if err := local.Upsert(ctx, m.Table, m.KeyColumn, row, matchColumn, matchValue); err != nil {
				return watermark, err
			}
			result.Written++
			result.Records = append(result.Records, name)
			watermark = later(watermark, cloudModified)
		}
		if len(docs) < pageSize {
			break
		}
		offset += len(docs)
	}
	return watermark, nil
}

// push sends local records changed since the watermark to ERPNext and returns
// the new watermark.
func push(ctx context.Context, client *erpnext.Client, local *db.Adapter, siblings []config.Mapping, m config.Mapping, since string, result *config.MappingResult) (string, error) {
	if m.IsChild {
		// Child rows are sent inside the parent document.
		return since, nil
	}
	if hasChildFieldMaps(m) {
		return since, fmt.Errorf("push of flattened child fields on a parent mapping is not supported; map the child DocType separately to push child rows")
	}
	if err := client.EnsureLocalNumberField(ctx, m.Doctype); err != nil {
		return since, err
	}
	columns := localColumns(m)
	limit := pageSize
	if m.ModifiedColumn == "" {
		// Without a local timestamp there is nothing to page on, so take one pass.
		limit = 0
	}
	watermark := since
	for {
		matchColumn, matchValue := partyMatch(m)
		rows, err := local.FetchSince(ctx, m.Table, columns, m.ModifiedColumn, m.KeyColumn, watermark, limit, matchColumn, matchValue)
		if err != nil {
			return watermark, err
		}
		if len(rows) == 0 {
			break
		}
		result.Read += len(rows)
		highest := watermark
		for _, row := range rows {
			key := asString(row[m.KeyColumn])
			if key == "" {
				result.Skipped++
				continue
			}
			localModified := asString(row[m.ModifiedColumn])
			cloudName, existing, found, err := findByLocalNumber(ctx, client, m.Doctype, key)
			if err != nil {
				return watermark, err
			}
			if found && m.ModifiedColumn != "" {
				cloudModified, _ := existing["modified"].(string)
				if newer(cloudModified, localModified) {
					result.Skipped++
					highest = later(highest, localModified)
					continue
				}
			}
			doc := buildCloudDoc(m, row)
			if err := attachChildRows(ctx, local, siblings, m, key, doc); err != nil {
				return watermark, err
			}
			if len(doc) == 0 {
				result.Skipped++
				highest = later(highest, localModified)
				continue
			}
			// The local document number is stored even when ERPNext replaces name
			// with its own series, so the next push updates this document.
			doc[erpnext.LocalNumberField] = key
			if found {
				_, err = client.Update(ctx, m.Doctype, cloudName, doc)
			} else {
				doc["name"] = key
				_, err = client.Create(ctx, m.Doctype, doc)
			}
			if err != nil {
				return watermark, fmt.Errorf("%s %s: %w", m.Doctype, key, err)
			}
			result.Written++
			result.Records = append(result.Records, key)
			highest = later(highest, localModified)
		}
		if limit == 0 {
			watermark = highest
			break
		}
		if highest == watermark {
			// The watermark did not move, so paging again would loop forever.
			break
		}
		watermark = highest
		if len(rows) < limit {
			break
		}
	}
	return watermark, nil
}

// findByLocalNumber locates the cloud document for a local key. ERPNext often
// keeps its own series name, so the lookup also matches the stored local number.
func findByLocalNumber(ctx context.Context, client *erpnext.Client, doctype, key string) (string, erpnext.Doc, bool, error) {
	doc, found, err := client.Get(ctx, doctype, key)
	if err != nil || found {
		return key, doc, found, err
	}
	name, found, err := client.FindNameByField(ctx, doctype, erpnext.LocalNumberField, key)
	if err != nil || !found {
		return "", nil, false, err
	}
	doc, found, err = client.Get(ctx, doctype, name)
	if err != nil || !found {
		return "", nil, false, err
	}
	return name, doc, true, nil
}

// attachChildRows adds child-table rows, keyed by the parent's child field
// (for example "items"), from every enabled child mapping of this DocType.
func attachChildRows(ctx context.Context, local *db.Adapter, siblings []config.Mapping, parent config.Mapping, parentKey string, doc erpnext.Doc) error {
	for _, child := range siblings {
		if !child.Enabled || !child.IsChild || !child.AllowsPush() || child.ParentType != parent.Doctype || child.ParentField == "" {
			continue
		}
		rows, err := local.FetchSince(ctx, child.Table, localColumns(child), "", child.KeyColumn, "", 0, "", "")
		if err != nil {
			return err
		}
		lines := make([]erpnext.Doc, 0)
		for _, row := range rows {
			if asString(row[child.ParentColumn]) != parentKey {
				continue
			}
			line := buildCloudDoc(child, row)
			delete(line, "parent")
			delete(line, "parenttype")
			delete(line, "parentfield")
			if len(line) == 0 {
				continue
			}
			lines = append(lines, line)
		}
		if len(lines) > 0 {
			doc[child.ParentField] = lines
		}
	}
	return nil
}

func mapsDocField(m config.Mapping, docField string) bool {
	for _, f := range m.Fields {
		if f.DocField == docField {
			return true
		}
	}
	return false
}

// sellingRates collects the selling price for each item. ERPNext keeps that
// rate on Item Price; Item.standard_rate is often zero.
func sellingRates(ctx context.Context, client *erpnext.Client) (map[string]float64, error) {
	rates := map[string]float64{}
	rank := map[string]int{}
	for offset := 0; ; offset += pageSize {
		docs, err := client.ListChanged(ctx, "Item Price", []string{"item_code", "price_list", "price_list_rate", "selling", "customer"}, "", offset, pageSize)
		if err != nil {
			return nil, err
		}
		for _, doc := range docs {
			considerSellingPrice(rates, rank, doc)
		}
		if len(docs) < pageSize {
			break
		}
	}
	return rates, nil
}

func considerSellingPrice(rates map[string]float64, rank map[string]int, doc erpnext.Doc) {
	code := asString(doc["item_code"])
	priority := sellingPriceRank(doc)
	if code == "" || priority == 0 || priority < rank[code] {
		return
	}
	rate, ok := asFloat(doc["price_list_rate"])
	if !ok {
		return
	}
	rates[code] = rate
	rank[code] = priority
}

func sellingPriceRank(doc erpnext.Doc) int {
	if !truthy(doc["selling"]) || asString(doc["customer"]) != "" {
		return 0
	}
	if qty, ok := asFloat(doc["min_qty"]); ok && qty > 0 {
		return 0
	}
	if asString(doc["price_list"]) == "Standard Selling" {
		return 2
	}
	return 1
}

func applySellingRate(doc erpnext.Doc, rates map[string]float64) {
	if len(rates) == 0 {
		return
	}
	code := asString(doc["item_code"])
	if code == "" {
		code = asString(doc["name"])
	}
	rate, ok := rates[code]
	if !ok {
		return
	}
	doc["standard_rate"] = rate
}

func truthy(value any) bool {
	switch v := value.(type) {
	case bool:
		return v
	case float64:
		return v != 0
	case int:
		return v != 0
	case string:
		return v == "1" || strings.EqualFold(v, "true")
	default:
		return false
	}
}

func asFloat(value any) (float64, bool) {
	switch v := value.(type) {
	case float64:
		return v, true
	case int:
		return float64(v), true
	case int64:
		return float64(v), true
	case string:
		var parsed float64
		if _, err := fmt.Sscan(v, &parsed); err != nil {
			return 0, false
		}
		return parsed, true
	default:
		return 0, false
	}
}

func hasChildFieldMaps(m config.Mapping) bool {
	for _, f := range m.Fields {
		if f.ChildTable != "" {
			return true
		}
	}
	return false
}

// buildLocalRow maps an ERPNext document onto a local row, including optional
// flattened child fields (same local table as the parent).
func buildLocalRow(m config.Mapping, doc erpnext.Doc) (db.Row, error) {
	name, _ := doc["name"].(string)
	row := db.Row{m.KeyColumn: name}
	if m.IsChild && m.ParentColumn != "" {
		if parent := asString(doc["parent"]); parent != "" {
			row[m.ParentColumn] = parent
		}
	}
	for _, f := range m.Fields {
		if f.Column == "" || f.Column == m.KeyColumn {
			continue
		}
		if f.ChildTable != "" {
			value, ok := childFieldValue(doc, f.ChildTable, f.DocField, f.ChildIndex)
			if chosen, keep := valueOrDefault(value, ok, f.Default); keep {
				row[f.Column] = chosen
			}
			continue
		}
		value, exists := doc[f.DocField]
		if chosen, keep := valueOrDefault(value, exists && f.DocField != "", f.Default); keep {
			row[f.Column] = chosen
		}
	}
	if column, value := partyMatch(m); column != "" && column != m.KeyColumn {
		row[column] = value
	}
	if asString(row[m.KeyColumn]) == "" {
		return nil, fmt.Errorf("document has no name for key column %s", m.KeyColumn)
	}
	return row, nil
}

func partyMatch(m config.Mapping) (string, string) {
	return m.LocalMatch()
}

func childFieldValue(doc erpnext.Doc, tableField, docField string, index int) (any, bool) {
	raw, ok := doc[tableField]
	if !ok || raw == nil {
		return nil, false
	}
	rows, ok := raw.([]any)
	if !ok {
		return nil, false
	}
	if index < 0 {
		index = 0
	}
	if index >= len(rows) {
		return nil, false
	}
	row, ok := rows[index].(map[string]any)
	if !ok {
		return nil, false
	}
	value, exists := row[docField]
	return value, exists
}

// buildCloudDoc builds an ERPNext update/create payload, omitting nulls and
// empty strings so ERPNext keeps existing values (avoids abs(None) crashes).
func buildCloudDoc(m config.Mapping, row db.Row) erpnext.Doc {
	doc := erpnext.Doc{}
	for _, f := range m.Fields {
		if f.ChildTable != "" || f.DocField == "" {
			continue
		}
		if serverManaged[f.DocField] {
			continue
		}
		var value any
		if f.Column != "" {
			value = row[f.Column]
		}
		if isBlank(value) {
			if f.Default != "" {
				doc[f.DocField] = f.Default
			}
			continue
		}
		if text, ok := value.(string); ok && strings.Contains(f.DocField, "date") && len(text) > 10 && text[4] == '-' && text[10] == ' ' {
			value = text[:10]
		}
		doc[f.DocField] = value
	}
	if m.IsChild {
		if parent := asString(row[m.ParentColumn]); parent != "" {
			doc["parent"] = parent
		}
		if m.ParentType != "" {
			doc["parenttype"] = m.ParentType
		}
		if m.ParentField != "" {
			doc["parentfield"] = m.ParentField
		}
	}
	return doc
}

// localIsNewer reports whether the stored local record was changed after the
// incoming cloud document, in which case the local copy wins.
func localIsNewer(ctx context.Context, local *db.Adapter, m config.Mapping, key, cloudModified string) bool {
	matchColumn, matchValue := partyMatch(m)
	row, found, err := local.Row(ctx, m.Table, m.KeyColumn, key, []string{m.ModifiedColumn}, matchColumn, matchValue)
	if err != nil || !found {
		return false
	}
	return newer(asString(row[m.ModifiedColumn]), cloudModified)
}

// docFields is the field list requested from ERPNext for a pull.
func docFields(m config.Mapping) []string {
	seen := map[string]bool{}
	fields := []string{}
	add := func(name string) {
		if name == "" || seen[name] {
			return
		}
		seen[name] = true
		fields = append(fields, name)
	}
	add("name")
	add("modified")
	if m.IsChild {
		add("parent")
		add("parenttype")
		add("parentfield")
	}
	for _, f := range m.Fields {
		if f.ChildTable != "" {
			// Child rows are loaded via a full Get of the parent document.
			continue
		}
		add(f.DocField)
	}
	return fields
}

// localColumns is the column list read from the local table for a push.
func localColumns(m config.Mapping) []string {
	seen := map[string]bool{}
	columns := []string{}
	add := func(name string) {
		if name == "" || seen[name] {
			return
		}
		seen[name] = true
		columns = append(columns, name)
	}
	add(m.KeyColumn)
	add(m.ModifiedColumn)
	add(m.ParentColumn)
	for _, f := range m.Fields {
		add(f.Column)
	}
	return columns
}

// valueOrDefault picks the ERPNext value, or the mapping default when that
// value is missing or blank. The bool is false when nothing should be written.
func valueOrDefault(value any, ok bool, fallback string) (any, bool) {
	if ok && !isBlank(value) {
		return forDatabase(value), true
	}
	if fallback != "" {
		return fallback, true
	}
	if ok {
		return forDatabase(value), true
	}
	return nil, false
}

func isBlank(value any) bool {
	if value == nil {
		return true
	}
	text, ok := value.(string)
	return ok && strings.TrimSpace(text) == ""
}

// forDatabase flattens a JSON value into something a driver can bind.
func forDatabase(value any) any {
	switch v := value.(type) {
	case string:
		if formatted, ok := asISOTimestamp(v); ok {
			return formatted
		}
		return v
	case nil, bool, float64, int64, int:
		return v
	case map[string]any, []any:
		encoded, err := json.Marshal(v)
		if err != nil {
			return fmt.Sprint(v)
		}
		return string(encoded)
	default:
		return fmt.Sprint(v)
	}
}

func asString(value any) string {
	switch v := value.(type) {
	case nil:
		return ""
	case string:
		return v
	case time.Time:
		return v.Format(db.TimeLayout)
	default:
		return fmt.Sprint(v)
	}
}

// timeLayouts covers the formats seen from ERPNext and the local drivers.
var timeLayouts = []string{
	"2006-01-02 15:04:05.999999",
	"2006-01-02 15:04:05",
	"2006-01-02T15:04:05.999999Z07:00",
	"2006-01-02T15:04:05Z07:00",
	"2006-01-02T15:04:05",
	"2006-01-02",
}

// asISOTimestamp rewrites ERPNext's "2006-01-02 15:04:05.999999" into the
// ISO form Frappe Books accepts for Datetime columns.
func asISOTimestamp(value string) (string, bool) {
	if !strings.Contains(value, " ") {
		return "", false
	}
	parsed, ok := parseTime(value)
	if !ok {
		return "", false
	}
	return parsed.UTC().Format("2006-01-02T15:04:05.000Z"), true
}

func parseTime(value string) (time.Time, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return time.Time{}, false
	}
	for _, layout := range timeLayouts {
		if t, err := time.Parse(layout, value); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// newer reports whether a is strictly after b, comparing to the second so
// sub second differences between the two systems do not flip the winner.
func newer(a, b string) bool {
	ta, okA := parseTime(a)
	tb, okB := parseTime(b)
	if !okA {
		return false
	}
	if !okB {
		return true
	}
	return ta.Truncate(time.Second).After(tb.Truncate(time.Second))
}

// later returns whichever timestamp is further ahead.
func later(current, candidate string) string {
	if candidate == "" {
		return current
	}
	if current == "" || newer(candidate, current) {
		return candidate
	}
	return current
}
