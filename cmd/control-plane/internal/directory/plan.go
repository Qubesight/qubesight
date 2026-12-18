// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package directory

// Import plan: what will happen for each row (create/update/unchanged/error) is computed by the same code for the preview and for the application.

// Row actions.
const (
	ActionCreate    = "create"
	ActionUpdate    = "update"
	ActionUnchanged = "unchanged"
	ActionError     = "error"
)

// ImportRow is a preview/apply row.
type ImportRow struct {
	Line    int     `json:"line"`
	Action  string  `json:"action"`
	Account Account `json:"account"`
	Error   string  `json:"error,omitempty"`
	ErrorEN string  `json:"error_en,omitempty"`
	Field   string  `json:"field,omitempty"`
}

// ImportSummary is the action counts.
type ImportSummary struct {
	Create    int `json:"create"`
	Update    int `json:"update"`
	Unchanged int `json:"unchanged"`
	Errors    int `json:"errors"`
}

// PlanImport compares the parsed rows with the existing records (by scope key). The same scope appearing a second time in the file is a row error
// (so that it does not stay unclear which one is valid).
func PlanImport(rows []CSVRow, existing map[string]Account) ([]ImportRow, ImportSummary) {
	out := make([]ImportRow, 0, len(rows))
	var sum ImportSummary
	seen := map[string]int{}
	for _, r := range rows {
		ir := ImportRow{Line: r.Line, Account: r.Account}
		switch {
		case r.Err != nil:
			ir.Action, ir.Error, ir.ErrorEN, ir.Field = ActionError, r.Err.TR, r.Err.EN, r.Err.Field
		default:
			k := r.Account.ScopeKey()
			if first, dup := seen[k]; dup {
				ir.Action = ActionError
				ir.Error = "aynı hesap ve kapsam dosyada daha önce geçti (satır " + itoa(first) + ")"
				ir.ErrorEN = "the same account and scope appeared earlier in the file (line " + itoa(first) + ")"
				ir.Field = "db_user"
				break
			}
			seen[k] = r.Line
			if cur, ok := existing[k]; !ok {
				ir.Action = ActionCreate
			} else if sameContent(cur, r.Account) {
				ir.Action = ActionUnchanged
			} else {
				ir.Action = ActionUpdate
			}
		}
		switch ir.Action {
		case ActionCreate:
			sum.Create++
		case ActionUpdate:
			sum.Update++
		case ActionUnchanged:
			sum.Unchanged++
		default:
			sum.Errors++
		}
		out = append(out, ir)
	}
	return out, sum
}

// ValidAccounts gives the accounts of the plan's error-free rows for ApplyImport.
func ValidAccounts(plan []ImportRow) []Account {
	var out []Account
	for _, r := range plan {
		if r.Action != ActionError {
			out = append(out, r.Account)
		}
	}
	return out
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}
