package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mistakeknot/intercore/internal/db"
)

type handoffFixture struct {
	t            *testing.T
	ic, root, id string
}

func (f handoffFixture) run(code int, program string, args ...string) []byte {
	f.t.Helper()
	cmd := exec.Command(program, args...)
	cmd.Dir = f.root
	cmd.Env = []string{"HOME=" + f.root, "PATH=" + os.Getenv("PATH"), "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_NOSYSTEM=1"}
	var errout bytes.Buffer
	cmd.Stderr = &errout
	data, err := cmd.Output()
	if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != code {
		f.t.Fatalf("want %d got %v, %s %s", code, err, data, errout.Bytes())
	}
	if program == f.ic && strings.Contains(strings.Join(args, " "), "run handoff") {
		for _, secret := range []string{f.root, "private-fixture", "secret-stage", "sensitive-route"} {
			if strings.Contains(string(data)+errout.String(), secret) {
				f.t.Fatalf("disclosed %q", secret)
			}
		}
	}
	return data
}
func (f handoffFixture) write(path, contents string) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.root, path), []byte(contents), 0600); err != nil {
		f.t.Fatal(err)
	}
}
func newHandoffFixture(t *testing.T) handoffFixture {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := handoffFixture{t, buildIC(t, ""), root, ""}
	f.run(0, "git", "init", "-q")
	f.write(".gitignore", "records.db*\npolicy\n")
	f.write("file", "one")
	f.write("policy", "rules")
	f.run(0, "git", "add", ".gitignore", "file")
	f.commit()
	f.run(0, f.ic, "--db=records.db", "init")
	f.id = strings.TrimSpace(string(f.run(0, f.ic, "--db=records.db", "run", "create", "--goal=private-fixture",
		"--phases=[\"secret-stage\",\"review\",\"done\"]",
		`--gates={"secret-stage→review":[{"Check":"artifact_exists","Phase":"secret-stage","Tier":"soft"}],"review→done":[]}`,
		`--metadata={"private":"private-fixture","close_gate":{"requirements":["runtime-evidence/v1"],"bead_id":"private-fixture"}}`)))
	return f
}
func (f handoffFixture) commit() {
	f.run(0, "git", "-c", "user.name=Test", "-c", "user.email=test@example.org", "commit", "-qam", "fixture")
}
func (f handoffFixture) sql(statement string, args ...any) {
	f.t.Helper()
	d, err := db.OpenExisting(filepath.Join(f.root, "records.db"), time.Second)
	if err != nil {
		f.t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.SqlDB().Exec(statement, args...); err != nil {
		f.t.Fatal(err)
	}
}
func (f handoffFixture) observe(code int, extra ...string) []byte {
	f.t.Helper()
	return f.run(code, f.ic, append([]string{"--db=records.db", "--json", "run", "handoff", f.id, "--policy=policy"}, extra...)...)
}

func TestRunHandoff(t *testing.T) {
	f := newHandoffFixture(t)
	original := f.observe(0, "--open-gate=review", "--open-gate=approval")
	var got struct {
		Status, Digest string
		Snapshot       struct {
			Schema      string
			Identity    string `json:"checkout_sha256"`
			RunID       string `json:"run_id"`
			Binding     struct{ Repository, Worktree, Head string }
			Gates       []string `json:"open_gates"`
			Transitions []struct {
				Checks []struct{ Check, Tier string }
			}
		}
	}
	if err := json.Unmarshal(original, &got); err != nil {
		t.Fatal(err)
	}
	sum := func(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }
	b := got.Snapshot.Binding
	if got.Snapshot.Schema != "ic.run-handoff/v2" || !handoffDigest.MatchString(got.Snapshot.Identity) {
		t.Fatal("missing checkout identity")
	}
	if got.Status != "observed" || len(got.Digest) != 64 || got.Snapshot.RunID != f.id || b.Repository != sum(f.root+"/.git") || b.Worktree != sum(f.root+"\x00"+f.root+"/.git") || b.Head != strings.TrimSpace(string(f.run(0, "git", "rev-parse", "HEAD"))) {
		t.Fatalf("unexpected snapshot %s", original)
	}
	if strings.Join(got.Snapshot.Gates, ",") != "approval,review" || len(got.Snapshot.Transitions) != 2 {
		t.Fatalf("gates missing %s", original)
	}
	for i, want := range []string{"artifact_exists:soft", "runtime_evidence:hard"} {
		rules := got.Snapshot.Transitions[i].Checks
		if len(rules) != 1 || rules[0].Check+":"+rules[0].Tier != want {
			t.Fatalf("wrong transition %d: %+v", i, rules)
		}
	}
	for _, field := range []string{`"acceptance":false`, `"permissions":false`, `"external_coverage":"unknown"`, `"priority":"unknown"`, `"spec":"unknown"`} {
		if !bytes.Contains(original, []byte(field)) {
			t.Fatalf("missing %s", field)
		}
	}
	pin := "--expect=" + got.Digest
	if !bytes.Equal(original, f.observe(0, "--open-gate=approval", "--open-gate=review")) {
		t.Fatal("unstable output")
	}
	if !bytes.Contains(f.observe(0, pin, "--open-gate=approval", "--open-gate=review"), []byte(`"status":"matched"`)) {
		t.Fatal("comparison not marked")
	}
	f.observe(1, pin, "--open-gate=approval")
	f.observe(1, "--expect="+strings.Repeat("0", 64))
	for _, bad := range []string{"--expect=", "--expect=bad", "--open-gate=bad/path", "--other=x", "--policy=another", "--open-gate="} {
		f.observe(3, bad)
	}
	f.run(3, f.ic, "--json", "run", "handoff", f.id, "--policy=policy")
	f.run(3, f.ic, "--db=records.db", "--json", "run", "handoff", f.id)
	f.run(2, f.ic, "--db=records.db", "--json", "run", "handoff", f.id, "--policy=missing")
	f.run(2, f.ic, "--db=records.db-absent.db", "--json", "run", "handoff", f.id, "--policy=policy")
	if _, err := os.Stat(filepath.Join(f.root, "records.db-absent.db")); !os.IsNotExist(err) {
		t.Fatal("created a missing database")
	}
	f.run(1, f.ic, "--db=records.db", "--json", "run", "handoff", "deadbeef", "--policy=policy")
}
func TestRunHandoffDetectsReplacedGitDirectory(t *testing.T) {
	f := newHandoffFixture(t)
	var original struct{ Digest string }
	if err := json.Unmarshal(f.observe(0), &original); err != nil {
		t.Fatal(err)
	}
	pin := "--expect=" + original.Digest
	f.observe(0, pin)
	// Keep the checkout, project database, policy, paths and HEAD the same.
	// Replace just the Git directory with a copy from a fresh clone.
	clone := filepath.Join(t.TempDir(), "copy")
	f.run(0, "git", "clone", "--quiet", "--no-local", ".", clone)
	gitDir := filepath.Join(f.root, ".git")
	if err := os.Rename(gitDir, filepath.Join(t.TempDir(), "prior")); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(clone, ".git"), gitDir); err != nil {
		t.Fatal(err)
	}
	f.observe(1, pin)
	f.observe(0)
}

func TestRunHandoffDetectsDrift(t *testing.T) {
	f := newHandoffFixture(t)
	var got struct{ Digest string }
	observe := func() string {
		t.Helper()
		if err := json.Unmarshal(f.observe(0), &got); err != nil {
			t.Fatal(err)
		}
		return "--expect=" + got.Digest
	}
	pin := observe()
	f.write("policy", "new")
	f.observe(1, pin)
	f.write("policy", "rules")
	f.write("untracked", "x")
	f.observe(1, pin)
	if err := os.Remove(filepath.Join(f.root, "untracked")); err != nil {
		t.Fatal(err)
	}
	f.write("file", "dirty")
	f.observe(1, pin)
	f.commit()
	f.observe(1, pin)
	pin = observe()
	f.sql("INSERT INTO routing_decisions(run_id,dispatch_id,project_dir,agent,selected_model,rule_matched,context_json) VALUES (?,?,?,?,?,?,?)", "elsewhere", "private-fixture", f.root, "agent", "model", "rule", "sensitive-route")
	f.observe(0, pin)
	f.sql("UPDATE routing_decisions SET run_id=?", f.id)
	f.observe(1, pin)
	if !bytes.Contains(f.observe(0), []byte(`"policy_status":"unknown"`)) {
		t.Fatal("missing policy attribution")
	}
	pin = observe()
	f.sql("UPDATE routing_decisions SET policy_hash=?", strings.Repeat("b", 64))
	f.observe(1, pin)
	if !bytes.Contains(f.observe(0), []byte(`"policy_status":"different"`)) {
		t.Fatal("policy drift missed")
	}
	pin = observe()
	f.sql("UPDATE routing_decisions SET context_json='new'")
	f.observe(1, pin)
	pin = observe()
	f.sql("UPDATE runs SET phase='review' WHERE id=?", f.id)
	f.observe(1, pin)
	pin = observe()
	f.sql("INSERT INTO run_artifacts(id,run_id,phase,path) VALUES('one',?,'review','private-fixture')", f.id)
	f.observe(1, pin)
	pin = observe()
	f.sql("UPDATE run_artifacts SET content_hash='new'")
	f.observe(1, pin)
	f.sql("UPDATE runs SET project_dir=? WHERE id=?", filepath.Dir(f.root), f.id)
	f.observe(1)
	f.sql("UPDATE runs SET project_dir=?,status='completed' WHERE id=?", f.root, f.id)
	f.observe(1)
	f.sql("UPDATE runs SET status='active',gate_rules='{}' WHERE id=?", f.id)
	if observation := f.observe(0); bytes.Contains(observation, []byte("artifact_exists")) || !bytes.Contains(observation, []byte("runtime_evidence")) {
		t.Fatal("empty stored map should override defaults and preserve mandatory checks")
	}
	f.sql("UPDATE runs SET gate_rules=? WHERE id=?", `{"secret-stage→review":[]}`, f.id)
	f.observe(2)
	f.sql("UPDATE runs SET gate_rules=? WHERE id=?", `{"secret-stage→review":[{"Check":"private-fixture"}],"review→done":[]}`, f.id)
	f.observe(2)
	f.sql("UPDATE runs SET gate_rules=NULL WHERE id=?", f.id)
	if !bytes.Contains(f.observe(0), []byte(`"source":"default-unless-spec"`)) {
		t.Fatal("default checks must be marked conditional")
	}
	f.sql("PRAGMA user_version=39")
	f.observe(2)
}

func TestRunHandoffBindsAllEvidenceTables(t *testing.T) {
	f := newHandoffFixture(t)
	var snap struct {
		Digest   string
		Snapshot struct {
			Evidence map[string]struct{ Count int }
		}
	}
	read := func() {
		t.Helper()
		if err := json.Unmarshal(f.observe(0), &snap); err != nil {
			t.Fatal(err)
		}
	}
	read()
	for _, row := range []struct{ table, insert string }{
		{"phase_events", "INSERT INTO phase_events(run_id,from_phase,to_phase) VALUES (?,'secret-stage','review')"},
		{"run_agents", "INSERT INTO run_agents(run_id,id,name) VALUES (?,'agent-one','private-fixture')"},
		{"run_artifacts", "INSERT INTO run_artifacts(run_id,id,phase,path) VALUES (?,'one','secret-stage','private-fixture')"},
		{"review_events", "INSERT INTO review_events(run_id,finding_id,agents_json,resolution,chosen_severity,impact) VALUES (?,'f','[]','private-fixture','low','x')"},
		{"routing_decisions", "INSERT INTO routing_decisions(run_id,agent,project_dir,selected_model,rule_matched) VALUES (?,'agent','private-fixture','model','rule')"},
		{"dispatch_events", "INSERT INTO dispatch_events(run_id,dispatch_id,from_status,to_status) VALUES (?,'private-fixture','running','completed')"},
		{"dispatch_terminals", "INSERT INTO dispatch_terminals(run_id,dispatch_id,attempt,status,from_status,terminal_source,evidence_status,event_id,created_at) VALUES (?,'private-fixture',1,'completed','running','collect','unrecorded',1,1)"},
	} {
		pin := snap.Digest
		f.sql(row.insert, f.id)
		read()
		if pin == snap.Digest || snap.Snapshot.Evidence[row.table].Count != 1 {
			t.Fatalf("did not capture %s", row.table)
		}
	}
	ro, err := db.OpenReadOnly(filepath.Join(f.root, "records.db"), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	if _, err = ro.SqlDB().Exec("UPDATE runs SET phase='review' WHERE id=?", f.id); err == nil {
		t.Fatal("read-only connection accepted writes")
	}
	f.observe(0, "--expect="+snap.Digest)
}

func TestRunHandoffRejectsImplicitStoreAndWrongRoot(t *testing.T) {
	f := newHandoffFixture(t)
	f.write(".gitignore", "policy\n")
	f.commit()
	f.observe(1)
	f.write(".gitignore", "records.db*\npolicy\n")
	f.commit()
	f.observe(0)
	sub := filepath.Join(f.root, "child")
	if err := os.Mkdir(sub, 0700); err != nil {
		t.Fatal(err)
	}
	f.run(0, "git", "mv", ".gitignore", "child/.gitignore")
	f.commit()
	if err := os.Rename(filepath.Join(f.root, "records.db"), filepath.Join(sub, "records.db")); err != nil {
		t.Fatal(err)
	}
	f.root = sub
	f.write("policy", "rules")
	f.observe(1)
}

func TestRunHandoffBindsLatestRuntimeReceipt(t *testing.T) {
	f := newHandoffFixture(t)
	f.sql(`INSERT INTO run_artifacts(id,run_id,phase,path,type,content_hash,created_at) VALUES
		('a',?1,'review','private-fixture','runtime-evidence/v1','first',1),
		('b',?1,'review','private-fixture','runtime-evidence/v1','second',1)`, f.id)
	var got struct{ Digest string }
	if err := json.Unmarshal(f.observe(0), &got); err != nil {
		t.Fatal(err)
	}
	// LatestActiveArtifactByType breaks created_at ties with rowid. The
	// values of all declared columns stay identical during the swap.
	f.sql("UPDATE run_artifacts SET rowid=3 WHERE id='a'")
	f.observe(1, "--expect="+got.Digest)
}

func TestRunHandoffBindsGateInputs(t *testing.T) {
	f := newHandoffFixture(t)
	f.sql("INSERT INTO runs(id,project_dir,goal) VALUES ('portfolio','','p')")
	f.sql("INSERT INTO runs(id,project_dir,goal,parent_run_id) VALUES ('sibling','other','s','portfolio')")
	f.sql("UPDATE runs SET scope_id='review-scope',parent_run_id='portfolio' WHERE id=?", f.id)
	f.sql("INSERT INTO dispatches(id,scope_id,project_dir) VALUES ('first',?,'p'), ('second','review-scope','p'), ('other','unrelated','p')", f.id)
	f.sql("INSERT INTO project_deps(portfolio_run_id,upstream_project,downstream_project) VALUES ('portfolio','other',?)", f.root)
	observe := func() string {
		t.Helper()
		var got struct{ Digest string }
		if err := json.Unmarshal(f.observe(0), &got); err != nil {
			t.Fatal(err)
		}
		return "--expect=" + got.Digest
	}
	pin := observe()
	f.sql("UPDATE dispatches SET input_tokens=1 WHERE id='other'")
	f.observe(0, pin)
	for _, change := range []string{
		"UPDATE dispatches SET input_tokens=1 WHERE id='first'",
		"UPDATE dispatches SET verdict_status='fail' WHERE id='second'",
		"UPDATE runs SET phase='done' WHERE id='sibling'",
		"DELETE FROM project_deps",
	} {
		pin = observe()
		f.sql(change)
		f.observe(1, pin)
	}
}
