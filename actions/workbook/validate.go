package workbook

// ValidationIssue refers to the edited workbook. Attribution is uncertain if
// an equivalent warning in a different section disappeared in the same edit.
type ValidationIssue struct {
	Line        int    `json:"line"`
	Path        string `json:"path"`
	Message     string `json:"message"`
	Attribution string `json:"attribution"`
}

type ValidationReport struct {
	Status         string            `json:"status"`
	File           string            `json:"file"`
	Original       string            `json:"original,omitempty"`
	Schema         string            `json:"schema,omitempty"`
	Issues         []ValidationIssue `json:"issues,omitempty"`
	NewCount       *int              `json:"new_issues,omitempty"`
	UncertainCount *int              `json:"uncertain_issues,omitempty"`
	Omitted        int               `json:"issues_omitted,omitempty"`
	Notes          []string          `json:"notes,omitempty"`
}

// Limit selects the same issues for both output formats. Totals cover all findings.
func (r ValidationReport) Limit(limit int) ValidationReport {
	if len(r.Issues) > limit {
		r.Omitted += len(r.Issues) - limit
		r.Issues = r.Issues[:limit]
	}
	return r
}
