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
			next, runErr = push(ctx, client, local, m, mark.Push, &result)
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

// pull copies documents changed since the watermark into the local table and
// returns the new watermark.
func pull(ctx context.Context, client *erpnext.Client, local *db.Adapter, m config.Mapping, since string, result *config.MappingResult) (string, error) {
	fields := docFields(m)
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
			row := db.Row{m.KeyColumn: name}
			for _, f := range m.Fields {
				if f.Column == m.KeyColumn {
					continue
				}
				row[f.Column] = forDatabase(doc[f.DocField])
			}
			if err := local.Upsert(ctx, m.Table, m.KeyColumn, row); err != nil {
				return watermark, err
			}
			result.Written++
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
func push(ctx context.Context, client *erpnext.Client, local *db.Adapter, m config.Mapping, since string, result *config.MappingResult) (string, error) {
	columns := localColumns(m)
	limit := pageSize
	if m.ModifiedColumn == "" {
		// Without a local timestamp there is nothing to page on, so take one pass.
		limit = 0
	}
	watermark := since
	for {
		rows, err := local.FetchSince(ctx, m.Table, columns, m.ModifiedColumn, m.KeyColumn, watermark, limit)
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
			existing, found, err := client.Get(ctx, m.Doctype, key)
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
			doc := erpnext.Doc{}
			for _, f := range m.Fields {
				if serverManaged[f.DocField] {
					continue
				}
				doc[f.DocField] = row[f.Column]
			}
			if len(doc) == 0 {
				result.Skipped++
				highest = later(highest, localModified)
				continue
			}
			if found {
				_, err = client.Update(ctx, m.Doctype, key, doc)
			} else {
				doc["name"] = key
				_, err = client.Create(ctx, m.Doctype, doc)
			}
			if err != nil {
				return watermark, fmt.Errorf("%s %s: %w", m.Doctype, key, err)
			}
			result.Written++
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

// localIsNewer reports whether the stored local record was changed after the
// incoming cloud document, in which case the local copy wins.
func localIsNewer(ctx context.Context, local *db.Adapter, m config.Mapping, key, cloudModified string) bool {
	row, found, err := local.Row(ctx, m.Table, m.KeyColumn, key, []string{m.ModifiedColumn})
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
	for _, f := range m.Fields {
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
	for _, f := range m.Fields {
		add(f.Column)
	}
	return columns
}

// forDatabase flattens a JSON value into something a driver can bind.
func forDatabase(value any) any {
	switch v := value.(type) {
	case nil, bool, string, float64, int64, int:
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
