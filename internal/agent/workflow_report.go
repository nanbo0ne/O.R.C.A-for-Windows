package agent

import (
	"encoding/json"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool/resultstore"
)

const (
	workflowPageTarget = 1 << 20
	// Reserve space for JSON envelopes, commas and
	// all status rows; leave half of the session FIFO for other tool calls.
	workflowDetailBudget = (8 << 20) - (64 << 10)
	workflowReviewLimit  = 32 // reserve half the result FIFO slots for other calls and report pages
)

type workflowReport struct {
	Counts  map[string]int       `json:"counts"`
	Items   []workflowItemResult `json:"items"`
	Omitted int                  `json:"omitted,omitempty"`
	Reports []workflowReportPage `json:"reports,omitempty"`
}
type workflowReportPage struct {
	Start int             `json:"start"`
	Count int             `json:"count"`
	Read  workflowReadRef `json:"read_tool_result"`
}
type workflowReadRef struct {
	Ref    string `json:"ref"`
	Offset int    `json:"offset"`
}

// The wave scheduler calls collect in input order after all workers drain.
// Encode one selected row at a time and release its strings. No giant
// unbounded marshal of the original batch, prompts or unselected results.
type workflowDetails struct {
	store                    *resultstore.Store
	items                    []json.RawMessage
	bytes, omitted, selected int
	sourceBytes, sources     int
	sourceRefs               []string
}

func (d *workflowDetails) collect(rows []workflowItemResult) {
	if d.store == nil {
		return
	}
	for i := len(d.items); i < len(rows); i++ {
		row := &rows[i]
		if row.Status == "blocked" {
			row.Error = ""
		}
		if row.source != "" {
			// Later waves may evict any handle issued now. Hold a bounded
			// selection in input order and issue handles at report time.
			if d.sources < workflowReviewLimit && len(row.source) <= workflowDetailBudget-d.sourceBytes {
				d.sources++
				d.sourceBytes += len(row.source)
				d.items = append(d.items, nil)
				continue
			}
			row.source = ""
			row.Omitted = true
		}
		d.items = append(d.items, d.encode(row))
	}
}

func (d *workflowDetails) encode(row *workflowItemResult) json.RawMessage {
	detail := len(row.Results) > 0 || row.Error != ""
	if detail {
		d.selected++
	}
	data, err := json.Marshal(row)
	row.Results = nil
	row.Error = ""
	// Short review references fit in the status reserve.
	keepRef := row.Read != nil
	row.Read = nil
	if err != nil || detail && !keepRef && d.bytes+len(data) > workflowDetailBudget {
		row.Omitted = true
		row.preview = ""
		data, _ = json.Marshal(row)
	}
	if row.Omitted {
		d.omitted++
	}
	d.bytes += len(data)
	return data
}

func workflowCounts(rows []workflowItemResult) map[string]int {
	counts := make(map[string]int)
	for _, row := range rows {
		counts[row.Status]++
	}
	return counts
}

// Later children and the report pages themselves can evict earlier results.
// Account for both byte and entry limits before serializing references.
func (d *workflowDetails) checkPreviews(rows []workflowItemResult) {
	// Every non-final page contains at least workflowPageTarget bytes.
	// Status totals and the JSON envelope fit in 256 bytes per page.
	bytes, pages := 0, 0
	if d.bytes+len(rows)+256 > maxToolOutputBytes-1024 {
		pages = (d.bytes + workflowPageTarget - 1) / workflowPageTarget
		bytes = d.bytes + len(rows) + pages*256
	}
	for i := range rows {
		row := &rows[i]
		if row.preview == "" || d.store.PreviewAvailable(row.preview, bytes, pages) {
			continue
		}
		row.preview = ""
		row.Omitted = true
		d.items[i], _ = json.Marshal(row)
		d.omitted++
	}
}

func (d *workflowDetails) result(a *Agent, rows []workflowItemResult) string {
	if d.store == nil {
		return workflowResult(rows)
	}
	d.collect(rows)
	for i := range rows {
		row := &rows[i]
		if row.source == "" {
			continue
		}
		if ref, ok := d.store.Retain(row.source); ok {
			row.Read = &workflowReadRef{Ref: ref}
			d.sourceRefs = append(d.sourceRefs, ref)
		} else {
			row.Omitted = true
		}
		row.source = ""
		d.items[i] = d.encode(row)
	}
	d.checkPreviews(rows)
	counts := workflowCounts(rows)
	summary := workflowReport{Counts: counts, Items: rows, Omitted: d.omitted}
	valid := d.store == a.runtimeTools.store()
	var inline string
	for start := 0; valid && start < len(d.items); {
		end, size := start, 0
		for end < len(d.items) && size < workflowPageTarget {
			size += len(d.items[end])
			end++
		}
		page, err := json.Marshal(struct {
			Counts  map[string]int    `json:"counts"`
			Items   []json.RawMessage `json:"items"`
			Omitted int               `json:"omitted,omitempty"`
		}{counts, d.items[start:end], d.omitted})
		if err != nil || d.store != a.runtimeTools.store() {
			valid = false
			break
		}
		if start == 0 && end == len(d.items) && len(page) <= maxToolOutputBytes-1024 {
			inline = string(page)
			break
		}
		ref, ok := d.store.Retain(string(page))
		if !ok {
			valid = false
			break
		}
		summary.Reports = append(summary.Reports, workflowReportPage{Start: start, Count: end - start, Read: workflowReadRef{Ref: ref}})
		start = end
	}
	// Guard against concurrent retention or expiry during page creation.
	if len(d.sourceRefs) != 0 || len(summary.Reports) != 0 {
		live := d.store.LiveRefs()
		for _, ref := range d.sourceRefs {
			valid = valid && live[ref]
		}
		for _, page := range summary.Reports {
			valid = valid && live[page.Read.Ref]
		}
	}
	for _, row := range rows {
		if row.preview != "" && !d.store.PreviewAvailable(row.preview, 0, 0) {
			valid = false
			break
		}
	}
	if !valid || d.store != a.runtimeTools.store() {
		// A session/permission reset closes the old store. Never retry on
		// the replacement and never advertise a dead or partial set of refs.
		summary.Reports = nil
		summary.Omitted = d.selected
	} else if inline != "" {
		return inline
	}
	data, _ := json.Marshal(summary)
	return string(data)
}
