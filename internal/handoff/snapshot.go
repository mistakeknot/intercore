// Package handoff describes a run in one read transaction. No check is
// executed here. Comparison of the snapshot cannot authorize a transition.
package handoff

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path/filepath"
	"regexp"
	"unicode/utf8"

	"github.com/mistakeknot/intercore/internal/db"
	"github.com/mistakeknot/intercore/internal/phase"
)

var ErrMismatch = errors.New("handoff binding mismatch")
var invalid = errors.New("invalid handoff evidence")
var digestPattern = regexp.MustCompile("^[a-f0-9]{64}$")

type Binding struct {
	Repository string `json:"repository"`
	Worktree   string `json:"worktree"`
	Head       string `json:"head"`
}

type Snapshot struct {
	Schema         string           `json:"schema"`
	RunID          string           `json:"run_id"`
	Binding        Binding          `json:"binding"`
	CheckoutSHA256 string           `json:"checkout_sha256"`
	Policy         string           `json:"policy_sha256"`
	Store          string           `json:"db_path_sha256"`
	RunHash        string           `json:"run_sha256"`
	Current        int              `json:"current_phase_index"`
	Transitions    []Transition     `json:"transitions"`
	OpenGates      []string         `json:"open_gates"`
	Evidence       map[string]Group `json:"evidence"`
	Routes         []Route          `json:"routes"`
	External       string           `json:"external_coverage"`
	Priority       string           `json:"priority"`
	Spec           string           `json:"spec"`
}

type Group struct {
	Count int      `json:"count"`
	Rows  []string `json:"row_sha256"`
}
type Route struct {
	ID       int64  `json:"id"`
	Dispatch string `json:"dispatch_id_sha256,omitempty"`
	Policy   string `json:"policy_sha256,omitempty"`
	Status   string `json:"policy_status"`
	Digest   string `json:"row_sha256"`
}
type Transition struct {
	Index  int     `json:"index"`
	From   string  `json:"from_sha256"`
	To     string  `json:"to_sha256"`
	Source string  `json:"source"`
	Checks []Check `json:"checks"`
}
type Check struct {
	Check string `json:"check"`
	Tier  string `json:"tier"`
	Phase string `json:"phase_sha256,omitempty"`
}

func SHA(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func fingerprint(s string) string { return SHA([]byte(s)) }

func (s Snapshot) Digest() (string, error) {
	b, err := json.Marshal(s)
	if err != nil {
		return "", err
	}
	return SHA(b), nil
}

// Each query is fixed by this package. Include every column in row
// fingerprints, but never expose free text, dispatch IDs or raw receipts.
func visit(ctx context.Context, tx *sql.Tx, query, id string, fn func(map[string]any, string) error) error {
	rows, err := tx.QueryContext(ctx, query, id)
	if err != nil {
		return err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return err
	}
	values := make([]any, len(cols))
	pointers := make([]any, len(cols))
	for i := range values {
		pointers[i] = &values[i]
	}
	for rows.Next() {
		if err := rows.Scan(pointers...); err != nil {
			return err
		}
		row := make(map[string]any, len(cols))
		for i, k := range cols {
			// Reject ambiguous coercions such as a blob becoming a base64 string
			// or a decoder replacing malformed text with U+FFFD.
			switch v := values[i].(type) {
			case string:
				if !utf8.ValidString(v) {
					return invalid
				}
			case int64, nil:
			default:
				return invalid
			}
			row[k] = values[i]
		}
		b, err := json.Marshal(row)
		if err != nil {
			return err
		}
		if err := fn(row, SHA(b)); err != nil {
			return err
		}
	}
	return rows.Err()
}

// Capture samples the current schema and authoritative rows together. The
// caller has already canonicalized the paths and the operator's gate list.
func Capture(ctx context.Context, d *db.DB, id, root, dbPath, policy string, binding Binding, checkout string, gates []string) (Snapshot, error) {
	if !digestPattern.MatchString(checkout) {
		return Snapshot{}, invalid
	}
	tx, err := d.SqlDB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Snapshot{}, err
	}
	defer tx.Rollback()
	var version int
	if err := tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil || version != db.CurrentSchemaVersion {
		return Snapshot{}, invalid
	}
	s := Snapshot{Schema: "ic.run-handoff/v2", RunID: id, Binding: binding, CheckoutSHA256: checkout,
		Policy: policy, Store: fingerprint(dbPath), OpenGates: gates,
		Evidence: map[string]Group{}, Routes: []Route{}, External: "unknown", Priority: "unknown", Spec: "unknown"}
	err = visit(ctx, tx, "SELECT * FROM runs WHERE id = ?", id, func(row map[string]any, hash string) error {
		s.RunHash = hash
		return s.describeRun(row, root)
	})
	if err != nil {
		return Snapshot{}, err
	}
	if s.RunHash == "" {
		return Snapshot{}, ErrMismatch
	}

	// The budget uses the run ID as its scope. Verdict checks instead use
	// the stored scope ID. Child dependencies span projects in one portfolio.
	for _, group := range []struct{ name, query string }{
		{"phase_events", "SELECT * FROM phase_events WHERE run_id = ? ORDER BY id"},
		{"run_agents", "SELECT * FROM run_agents WHERE run_id = ? ORDER BY id"},
		// Match LatestActiveArtifactByType, including its same-second tiebreaker.
		{"run_artifacts", "SELECT * FROM run_artifacts WHERE run_id = ? ORDER BY created_at DESC, rowid DESC"},
		{"review_events", "SELECT * FROM review_events WHERE run_id = ? ORDER BY id"},
		{"routing_decisions", "SELECT * FROM routing_decisions WHERE run_id = ? ORDER BY id"},
		{"dispatch_events", "SELECT * FROM dispatch_events WHERE run_id = ? ORDER BY id"},
		{"dispatch_terminals", "SELECT * FROM dispatch_terminals WHERE run_id = ? ORDER BY dispatch_id"},
		{"dispatches", `SELECT * FROM dispatches WHERE scope_id = ?1
			OR scope_id = (SELECT NULLIF(scope_id, '') FROM runs WHERE id = ?1) ORDER BY id`},
		{"project_deps", `SELECT d.* FROM project_deps d JOIN runs r
			ON d.portfolio_run_id = r.parent_run_id AND d.downstream_project = r.project_dir
			WHERE r.id = ? ORDER BY d.id`},
		{"upstream_runs", `SELECT u.* FROM runs u JOIN project_deps d
			ON u.parent_run_id = d.portfolio_run_id AND u.project_dir = d.upstream_project
			JOIN runs r ON d.portfolio_run_id = r.parent_run_id AND d.downstream_project = r.project_dir
			WHERE r.id = ? ORDER BY u.created_at, u.rowid`},
	} {
		g := Group{Rows: []string{}}
		err = visit(ctx, tx, group.query, id, func(row map[string]any, hash string) error {
			g.Rows = append(g.Rows, hash)
			if group.name == "routing_decisions" {
				decisionID, ok := row["id"].(int64)
				if !ok {
					return invalid
				}
				r := Route{ID: decisionID, Digest: hash, Status: "unknown"}
				if dispatch, _ := row["dispatch_id"].(string); dispatch != "" {
					r.Dispatch = fingerprint(dispatch)
				}
				if p, _ := row["policy_hash"].(string); digestPattern.MatchString(p) {
					r.Policy = p
					r.Status = "different"
					if p == policy {
						r.Status = "same"
					}
				}
				s.Routes = append(s.Routes, r)
			}
			return nil
		})
		if err != nil {
			return Snapshot{}, err
		}
		g.Count = len(g.Rows)
		s.Evidence[group.name] = g
	}
	return s, nil
}

func (s *Snapshot) describeRun(row map[string]any, root string) error {
	project, _ := row["project_dir"].(string)
	if row["status"] != phase.StatusActive || !filepath.IsAbs(project) {
		return ErrMismatch
	}
	resolved, err := filepath.EvalSymlinks(project)
	if err != nil || resolved != root {
		return ErrMismatch
	}
	r := &phase.Run{ProjectDir: project}
	if row["metadata"] != nil {
		m, ok := row["metadata"].(string)
		if !ok {
			return invalid
		}
		r.Metadata = &m
	}
	if row["parent_run_id"] != nil {
		p, ok := row["parent_run_id"].(string)
		if !ok {
			return invalid
		}
		r.ParentRunID = &p
	}
	budget, ok := row["budget_enforce"].(int64)
	if !ok {
		return invalid
	}
	r.BudgetEnforce = budget != 0
	if row["phases"] != nil {
		raw, _ := row["phases"].(string)
		r.Phases, err = phase.ParsePhaseChain(raw)
		if err != nil {
			return invalid
		}
	}
	chain := phase.ResolveChain(r)
	if row["gate_rules"] != nil {
		raw, _ := row["gate_rules"].(string)
		r.GateRules, err = phase.ParseGateRules(raw)
		// The store and evaluator treat a legacy empty map as an explicit
		// override. For nonempty rules require the complete active chain.
		if err != nil || r.GateRules == nil || (len(r.GateRules) > 0 && phase.ValidateGateRulesForChain(chain, r.GateRules) != nil) {
			return invalid
		}
	}
	current, _ := row["phase"].(string)
	s.Current = phase.ChainPhaseIndex(chain, current)
	if s.Current < 0 {
		return invalid
	}
	for i := 0; i < len(chain)-1; i++ {
		from, to := chain[i], chain[i+1]
		rules, source := phase.DeclaredRules(r, from, to)
		if source == "default" {
			source = "default-unless-spec"
		}
		t := Transition{Index: i, From: fingerprint(from), To: fingerprint(to), Source: source, Checks: []Check{}}
		for _, rule := range rules {
			c := Check{Check: rule.Check, Tier: rule.Tier}
			if c.Tier == "" {
				c.Tier = "inherited"
			}
			if rule.Phase != "" {
				c.Phase = fingerprint(rule.Phase)
			}
			t.Checks = append(t.Checks, c)
		}
		s.Transitions = append(s.Transitions, t)
	}
	return nil
}
