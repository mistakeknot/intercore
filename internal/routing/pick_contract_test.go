package routing

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"strings"
	"testing"
)

var updatePickContract = flag.Bool("update-pick-contract", false, "regenerate the synthetic Layer 3 picker contract")

func TestPickContract(t *testing.T) {
	// Preserve preference order, including the producer's position before exclusion.
	roles := map[string]row{}
	tuples := map[string]row{}
	for _, role := range []string{
		"implementation", "research", "routine-execution", "architecture",
		"review", "independent_review", "cross-lab-review", "critical_security_gates", "critical_merge_gates",
		"complex_judgment", "security_and_high_blast_radius", "security_contracts", "notion-direct-mcp", "fable",
	} {
		q := PickRequest{Role: role}
		requiresExclusion := q.preferences() == nil
		if requiresExclusion {
			q.ExcludeLab = "openai"
		}
		var prefs []row
		for _, p := range q.preferences() {
			prefs = append(prefs, row{"model": p.model, "worst_band": p.worst})
			// Exercise the actual wire target construction for each catalog entry.
			r := PickReceipt{Headroom: map[string]PickHeadroom{p.lab: {Band: surplus, Eligible: true}}}
			r.rank([]preference{p})
			s := r.Selected
			if s == nil || s.Model != p.model {
				t.Fatalf("missing target for %s", p.model)
			}
			tuples[s.Model] = row{"lab": s.Lab, "provider": s.Provider, "driverKind": s.Driver, "model": s.Model, "options": s.Options}
		}
		roles[role] = row{"requires_exclude_lab": requiresExclusion, "preferences": prefs}
	}
	// Model the verified CLI envelope. TestRoutePickContract checks both
	// examples against the real CLI and ratified policy bytes.
	receipts := map[string]PickReceipt{}
	for status, week := range map[string]string{"selected": "0.25", "hold": "0.10"} {
		doc := strings.NewReplacer("0.9", week, "0.8", "0.25").Replace(neonDoc)
		r := (PickRequest{Role: "implementation", Now: replayNow, Neon: []byte(doc)}).Pick()
		if r.Status != status {
			t.Fatalf("expected %s, got %s", status, r.Status)
		}
		r.PolicyVerified = true
		receipts[status] = r
	}
	contract := row{
		"schema_version": receipts["selected"].Version, "policy_sha256": PickPolicySHA256,
		"band_order": bandOrder, "roles": roles, "tuples": tuples, "receipts": receipts,
	}
	data, err := json.MarshalIndent(contract, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	data = append(data, '\n')
	const path = "testdata/pick-v1.json"
	if *updatePickContract {
		if err := os.WriteFile(path, data, 0644); err != nil {
			t.Fatal(err)
		}
	}
	golden, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(golden, data) {
		t.Fatal("picker contract changed; review before regenerating with -update-pick-contract")
	}
}
