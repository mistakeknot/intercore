package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/mistakeknot/intercore/internal/cli"
	"github.com/mistakeknot/intercore/internal/db"
	"github.com/mistakeknot/intercore/internal/observability"
	"github.com/mistakeknot/intercore/internal/sentinel"
	"github.com/mistakeknot/intercore/internal/state"
)

const version = "0.3.5"

var (
	flagDB      string
	flagTimeout time.Duration
	flagVerbose bool
	flagJSON    bool
	flagVV      bool // double-verbose for debug level
)

// globalArgs holds the global flags accepted anywhere on the command line, plus
// the subcommand and its remaining arguments.
type globalArgs struct {
	subcommand  string
	subArgs     []string
	db          string
	busyTimeout time.Duration
	verbose     bool
	vv          bool
	json        bool
}

const defaultBusyTimeout = 5 * time.Second

// commandsWithOwnTimeout lists the subcommands whose --timeout is their own
// deadline. For every other command --timeout still sets the SQLite busy timeout.
var commandsWithOwnTimeout = map[string]map[string]bool{
	"dispatch": {"spawn": true, "wait": true},
	"lock":     {"acquire": true},
}

// parseGlobalArgs accepts global flags before or after the subcommand. Go's flag
// package stops at the first non-flag argument, so "ic init --db=x" would miss --db.
func parseGlobalArgs(args []string) (globalArgs, error) {
	var g globalArgs
	var timeouts []string
	busyTimeoutSet := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case strings.HasPrefix(arg, "--db="):
			g.db = strings.TrimPrefix(arg, "--db=")
		case arg == "--db" && i+1 < len(args):
			i++
			g.db = args[i]
		case strings.HasPrefix(arg, "--busy-timeout="):
			val := strings.TrimPrefix(arg, "--busy-timeout=")
			d, err := time.ParseDuration(val)
			if err != nil {
				return g, fmt.Errorf("invalid busy timeout: %s", val)
			}
			g.busyTimeout = d
			busyTimeoutSet = true
		case strings.HasPrefix(arg, "--timeout="):
			timeouts = append(timeouts, arg)
		case arg == "--verbose":
			g.verbose = true
		case arg == "-vv":
			g.verbose = true
			g.vv = true
		case arg == "--json":
			g.json = true
		default:
			if g.subcommand == "" {
				g.subcommand = arg
			} else {
				g.subArgs = append(g.subArgs, arg)
			}
		}
	}
	if len(g.subArgs) > 0 && commandsWithOwnTimeout[g.subcommand][g.subArgs[0]] {
		g.subArgs = append(g.subArgs, timeouts...)
	} else {
		for _, arg := range timeouts {
			val := strings.TrimPrefix(arg, "--timeout=")
			d, err := time.ParseDuration(val)
			if err != nil {
				return g, fmt.Errorf("invalid timeout: %s", val)
			}
			if !busyTimeoutSet {
				g.busyTimeout = d
			}
		}
	}
	if g.busyTimeout == 0 {
		g.busyTimeout = defaultBusyTimeout
	}
	return g, nil
}

func main() {
	g, parseErr := parseGlobalArgs(os.Args[1:])
	if parseErr != nil {
		fmt.Fprintf(os.Stderr, "ic: %v\n", parseErr)
		os.Exit(3)
	}
	flagDB, flagTimeout, flagVerbose, flagVV, flagJSON = g.db, g.busyTimeout, g.verbose, g.vv, g.json
	subcommand, subArgs := g.subcommand, g.subArgs

	if subcommand == "" {
		printUsage()
		os.Exit(0)
	}

	// Initialize structured logging
	logLevel := slog.LevelWarn
	if envLevel := os.Getenv("IC_LOG_LEVEL"); envLevel != "" {
		logLevel = observability.ParseLevel(envLevel)
	} else if flagVV {
		logLevel = slog.LevelDebug
	} else if flagVerbose {
		logLevel = slog.LevelInfo
	}
	slog.SetDefault(slog.New(observability.NewHandler(os.Stderr, logLevel)))

	ctx := context.Background()
	var exitCode int

	switch subcommand {
	case "init":
		exitCode = cmdInit(ctx)
	case "version":
		exitCode = cmdVersion(ctx, subArgs)
	case "health":
		exitCode = cmdHealth(ctx)
	case "sentinel":
		exitCode = cmdSentinel(ctx, subArgs)
	case "state":
		exitCode = cmdState(ctx, subArgs)
	case "dispatch":
		exitCode = cmdDispatch(ctx, subArgs)
	case "run":
		exitCode = cmdRun(ctx, subArgs)
	case "goal":
		exitCode = cmdGoal(ctx, subArgs)
	case "events":
		exitCode = cmdEvents(ctx, subArgs)
	case "gate":
		exitCode = cmdGate(ctx, subArgs)
	case "lock":
		exitCode = cmdLock(ctx, subArgs)
	case "interspect":
		exitCode = cmdInterspect(ctx, subArgs)
	case "discovery":
		exitCode = cmdDiscovery(ctx, subArgs)
	case "portfolio":
		exitCode = cmdPortfolio(ctx, subArgs)
	case "lane":
		exitCode = cmdLane(ctx, subArgs)
	case "config":
		exitCode = cmdConfig(ctx, subArgs)
	case "autonomy":
		exitCode = cmdAutonomy(ctx, subArgs)
	case "agency":
		exitCode = cmdAgency(ctx, subArgs)
	case "compat":
		exitCode = cmdCompat(ctx, subArgs)
	case "route":
		exitCode = cmdRoute(ctx, subArgs)
	case "cost":
		exitCode = cmdCost(ctx, subArgs)
	case "scheduler":
		exitCode = cmdScheduler(ctx, subArgs)
	case "coordination":
		exitCode = cmdCoordination(ctx, subArgs)
	case "publish":
		exitCode = cmdPublish(ctx, subArgs)
	case "landed":
		exitCode = cmdLanded(ctx, subArgs)
	case "session":
		exitCode = cmdSession(ctx, subArgs)
	case "situation":
		exitCode = cmdSituation(ctx, subArgs)
	case "receipt":
		exitCode = cmdReceipt(ctx, subArgs)
	case "quota":
		exitCode = cmdQuota(ctx, subArgs)
	default:
		slog.Error("unknown command", "command", subcommand)
		printUsage()
		exitCode = 3
	}

	os.Exit(exitCode)
}

func printUsage() {
	fmt.Println(usageText())
}

// usageText is the text `ic` prints with no command. TestUsageListsEveryCommand
// checks that every command dispatched in main() has a line here.
func usageText() string {
	return `ic — intercore state database CLI

Usage: ic [flags] <command> [args]

Commands:
  init                          Initialize the database
  version                       Print version info
  health                        Check database health
  sentinel check <n> <s> --interval=<sec>  Check/claim a sentinel
  sentinel reset <n> <s>        Reset a sentinel
  sentinel list                 List all sentinels
  sentinel prune --older-than=<dur>  Prune old sentinels
  state set <k> <s> [--ttl=<dur>]   Set state (reads JSON from stdin)
  state get <k> <s>             Get state
  state delete <k> <s>          Delete state
  state list <k>                List scope_ids for a key
  state prune                   Prune expired state
  dispatch spawn [opts]         Spawn an agent dispatch (--parent-dispatch=<id>)
  dispatch status <id>          Show dispatch status
  dispatch list [--active]      List dispatches
  dispatch poll <id>            Poll dispatch liveness
  dispatch wait <id> [--timeout=<dur>]  Wait for dispatch completion
  dispatch kill <id>            Kill a dispatch
  dispatch prune --older-than=<dur>  Prune old dispatches
  dispatch retry <id> [--escalate] [--chain-key=K]  Retry (or escalate) a failed dispatch
  dispatch reconcile [--lease=<dur>]  Record dead agents, release abandoned reservations
  run create --project=<dir> --goal=<text> [--metadata=JSON] [opts]  Create a run
  run create --projects=<p1>,<p2> --goal=<text>    Create portfolio run
  run status <id>               Show run details
  run advance <id> [--priority=N]  Advance to next phase
  run phase <id>                Print current phase
  run current [--project=<dir>]  Print active run ID for project
  run list [--active] [--portfolio]  List runs (--portfolio = portfolio only)
  run events <id>               Show phase event audit trail
  run skip <id> <phase> --reason=<text>  Pre-skip a phase
  run rollback <id> --to-phase=<p> [--reason=<text>] [--dry-run]
  run rollback <id> --layer=code [--phase=<p>] [--format=json|text]
  run replay <id> [--mode=simulate|reexecute] [--allow-live] [--limit=N]
  run replay inputs <id> [--limit=N]   List recorded nondeterministic inputs
  run replay record <id> --kind=<kind> [--key=<k>] [--payload=<json>] [--artifact-ref=<ref>]
  run tokens <id>               Token aggregation across dispatches
  run budget <id>               Check budget thresholds (exit 1=exceeded)
  run cancel <id>               Cancel a run
  run set <id> [--complexity=N] [--auto-advance=bool] [--force-full=bool] [--max-dispatches=N] [--metadata-merge=JSON]
  run create ... [--budget-enforce] [--max-agents=N]  Enable budget enforcement
  run agent add <run> --type=<t> [--name=<n>] [--dispatch-id=<id>]
  run agent list <run>          List agents for run
  run agent update <id> --status=<s>  Update agent status
  run artifact add <run> --phase=<p> --path=<f> [--type=<t>]
  run artifact list <run> [--phase=<p>]  List artifacts for run
  goal                           Goal entity: create, show, list, close, audit, lint-condition, successor
  events tail <run_id|--all> [--follow] [--consumer=<name>]
  events tail ... [--since-phase=N] [--since-dispatch=N] [--limit=N]
  events record --source=<s> --type=<t> --payload=<json> [opts]  Record event
  events list-agency [--agency=<name>] [--run=<id>] [--since=N]  Query agency lifecycle events
  events cursor list             List named cursors
  events cursor reset <name>     Reset a named cursor
  gate check <run_id> [--priority=N]   Dry-run gate evaluation (0=pass, 1=fail)
  gate override <run_id> --reason=<s>  Force advance past failing gate
  gate rules [--phase=<from>]          Show gate conditions
  lock acquire <name> <scope> [--timeout=<dur>] [--owner=<s>]  Acquire a lock
  lock release <name> <scope> [--owner=<s>]  Release a lock
  lock list                     List active locks
  lock stale [--older-than=<dur>]  List stale locks
  lock clean [--older-than=<dur>]  Remove stale locks
  interspect record --agent=<name> --type=<type> [opts]  Record evidence event
  interspect query [--agent=<name>] [--since=<id>]      Query evidence events
  discovery submit [opts]       Submit a discovery (--source, --source-id, --title required)
  discovery status <id>         Show discovery details
  discovery list [opts]         List discoveries (--source, --status, --tier, --limit)
  discovery score <id> --score=<0.0-1.0>  Score a discovery
  discovery promote <id> --bead-id=<bid> [--force]  Promote to bead
  discovery dismiss <id>        Dismiss a discovery
  discovery feedback <id> --signal=<type> [--data=@file] [--actor=<name>]
  discovery profile             Show interest profile
  discovery profile update --keyword-weights=<json> --source-weights=<json>
  discovery decay --rate=<0.0-1.0> [--min-age=<sec>]  Decay old scores
  discovery rollback --source=<s> --since=<ts>  Rollback source discoveries
  discovery search --embedding=@<file> [opts]  Semantic search
  lane create --name=<n> [--type=standing|arc] [--description=<s>] [--intent=<s>]  Create a lane
  lane list [--active] [--status=<s>]  List lanes
  lane status <id-or-name>      Show lane details
  lane update --name=<n> --intent=<s>  Set a lane's intent
  lane sync <id-or-name> --bead-ids=<id1,id2,...>  Snapshot lane bead membership
  lane members <id-or-name>     List beads in a lane
  lane events <id>              Show lane events
  lane velocity [--days=N]      Starvation and throughput per lane (default 7 days)
  lane close <id>               Close a lane
  agency load <stage|all> --run=<id> --spec-dir=<path>  Load agency specs for a run
  agency validate <file>... | --all --spec-dir=<path>  Validate an agency spec
  agency show <stage> --spec-dir=<path>  Show one stage spec
  agency capabilities <run>     Show agent capabilities for a run
  scheduler submit --prompt-file=<f> [--project=<dir>] [--type=<t>] [--session=<id>] [--name=<n>] [--run-id=<id>] [--model=<m>] [--priority=N]  Queue a job
  scheduler status <job-id>     Show job status
  scheduler stats               Show scheduler counters
  scheduler list [--status=<s>] [--limit=N]  List jobs
  scheduler pause               Pause the scheduler
  scheduler resume              Resume the scheduler
  scheduler cancel <job-id> [--force]  Cancel a job (--force also kills a running dispatch)
  scheduler requeue <job-id> --confirm-not-running  Return a quarantined job to pending
  scheduler unblock <job-id> --confirm-not-running  Clear a job's retry block
  scheduler prune [--older-than=<dur>]  Prune finished jobs (default 24h)
  coordination reserve --owner=<o> --scope=<s> --pattern=<p> [--type=<t>] [--exclusive] [--ttl=<sec>] [--reason=<s>] [--dispatch=<id>] [--run=<id>]  Reserve files
  coordination release <id>     Release a reservation (or --owner=<o> --scope=<s>)
  coordination check --scope=<s> --pattern=<p> [--exclude-owner=<o>]  Check for conflicts
  coordination list [--scope=<s>] [--owner=<o>] [--type=<t>] [--active]  List reservations
  coordination sweep [--older-than=<dur>] [--dry-run]  Expire stale reservations
  coordination transfer --from=<o> --to=<o> --scope=<s> [--force]  Hand reservations to another owner
  landed record --commit=<sha> --project=<dir> [--branch=<b>] [--dispatch=<id>] [--run=<id>] [--bead=<id>] [--session=<id>] [--files=N] [--insertions=N] [--deletions=N]  Record a landed change
  landed list [--project=<dir>] [--bead=<id>] [--run=<id>] [--session=<id>] [--since=<rfc3339>] [--limit=N] [--include-reverted]  List landed changes
  landed revert --commit=<sha> --project=<dir> --reverted-by=<sha>  Mark a landed change reverted
  landed summary [--project=<dir>] [--bead=<id>] [--since=<rfc3339>] [--days=N]  Summarize landed changes
  portfolio dep add <id> --upstream=<p> --downstream=<p>  Add dependency
  portfolio dep list <id>       List dependencies for portfolio
  portfolio dep remove <id> --upstream=<p> --downstream=<p>  Remove dependency
  portfolio relay <id> [--interval=2s]  Run event relay for portfolio
  autonomy status               Show declared delegation level + what it derives
  config set <key> <value>      Set a kernel config value
  config get <key>              Get a kernel config value
  config list [--verbose]       List kernel config values
  route model --phase=<p> --category=<c> --agent=<a> [--calibration=<path>]  Resolve a single model
  route batch --phase=<p> [--calibration=<path>] <agents...>  Resolve models for multiple agents
  route dispatch --tier=<name>  Resolve dispatch tier to model
  route table [--phase=<p>]     Show full routing table
  route record --agent=<a> --model=<m> --rule=<r>  Record a routing decision
  route list [--agent=<a>] [--model=<m>]  List routing decisions
  route prune [--older-than=30d] [--archive-dir=<d>|--no-archive] [--dry-run] [--vacuum]  Archive and delete old routing decisions
  route restore <archive.jsonl.gz>...  Re-insert archived routing decisions
  cost reconcile <run> --billed-in=N --billed-out=N [--dispatch=<id>] [--source=<s>]
  cost list <run> [--limit=N]   List past reconciliations
  publish <ver>                  Publish plugin (bump + push + sync)
  publish --patch                Auto-increment patch version
  publish doctor [--fix]         Detect/fix drift and health issues
  publish clean                  Prune orphaned cache dirs
  publish status [--all]         Show publish health
  publish init                   Register new plugin in marketplace
  session start --session=<id> --project=<dir> [opts]  Register a session
  session attribute --session=<id> [--bead=<id>] [opts]  Record attribution
  session end --session=<id>    End a session
  session current --session=<id> [--project=<dir>]  Show latest attribution
  session list [--project=<dir>] [--active-only]    List sessions
  session tokens --session=<id> [--input=N] [--output=N] [--cache-creation=N] [--cache-read=N] [--project=<dir>]  Add token counts
  situation snapshot [opts]      Unified observation layer, including agency status
  receipt emit --agent=<id> --model=<m> --content=<s>  Sign + store an action receipt (prints receipt_id)
  receipt find --agent=<id> --parent-run=<id> --content-hash=<hex>  Resolve an existing action receipt
  receipt verify <receipt_id>   Verify a signed action receipt (exit 0=valid,1=not-found,2=bad-sig,3=bad-schema,4=unknown-key)
  receipt verify --since=<dur>  Bulk-verify recent receipts; JSONL summary
  receipt keygen --agent=<id>   Provision/rotate an agent signing key
  quota observe [--samples=<path>] [--since=<rfc3339>] [--accounts-json=<path>]  Ingest pool samples and record resets
  quota unused [--provider=<p>] [--account=<id>] [--days=N] [--limit=N]  List recorded quota resets and summary
  compat status                 Show migration status
  compat check <key>            Check if key has data in DB

Flags:
  --db=<path>       Database path (default: .clavain/intercore.db)
  --busy-timeout=<dur>  SQLite busy timeout (default: 5s)
  --timeout=<dur>   Deadline for dispatch spawn, dispatch wait and lock acquire;
                    for other commands, the busy timeout (--busy-timeout wins)
  --verbose         Verbose output
  --json            JSON output`
}

// resolveDBPath finds the database path.
func resolveDBPath() (string, error) {
	if flagDB != "" {
		if err := validateDBPath(flagDB); err != nil {
			return "", err
		}
		return flagDB, nil
	}

	// Walk up from CWD looking for .clavain/intercore.db
	dir, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("cannot determine working directory: %w", err)
	}

	for {
		candidate := filepath.Join(dir, ".clavain", "intercore.db")
		if _, err := os.Stat(candidate); err == nil {
			return candidate, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}

	// Default: create under CWD
	return filepath.Join(".clavain", "intercore.db"), nil
}

// validateDBPath prevents path traversal attacks.
func validateDBPath(path string) error {
	cleaned := filepath.Clean(path)
	if filepath.Ext(cleaned) != ".db" {
		return fmt.Errorf("ic: db path must have .db extension: %s", path)
	}
	if strings.Contains(cleaned, "..") {
		return fmt.Errorf("ic: db path must not contain '..': %s", path)
	}
	abs, err := filepath.Abs(cleaned)
	if err != nil {
		return fmt.Errorf("ic: db path: %w", err)
	}
	cwd, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("ic: cannot determine working directory: %w", err)
	}
	if !strings.HasPrefix(abs, cwd+string(filepath.Separator)) && abs != cwd {
		return fmt.Errorf("ic: db path must be under current directory: %s resolves to %s", path, abs)
	}
	return nil
}

func openDB() (*db.DB, error) {
	path, err := resolveDBPath()
	if err != nil {
		return nil, err
	}
	return db.Open(path, flagTimeout)
}

// --- Commands ---

func cmdInit(ctx context.Context) int {
	path, err := resolveDBPath()
	if err != nil {
		slog.Error("init failed", "error", err)
		return 2
	}

	// Ensure parent directory exists with restricted permissions
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		slog.Error("init: cannot create directory", "value", dir, "error", err)
		return 2
	}

	d, err := db.Open(path, flagTimeout)
	if err != nil {
		slog.Error("init failed", "error", err)
		return 2
	}
	defer d.Close()

	if err := d.Migrate(ctx); err != nil {
		slog.Error("init: migration failed", "error", err)
		return 2
	}

	// Ensure DB file has restricted permissions (owner read/write only).
	// SQLite creates files with the process umask, which may be too permissive.
	if err := os.Chmod(path, 0600); err != nil {
		slog.Warn("init: could not set file permissions", "error", err)
	}

	v, _ := d.SchemaVersion()
	fmt.Printf("initialized %s (schema v%d)\n", path, v)
	return 0
}

func cmdVersion(ctx context.Context, args []string) int {
	stamp := CurrentBuildStamp()

	// `ic version --json` exists so a health check can compare this binary's
	// commit against the repo without parsing human-formatted output. The
	// provenance check that consumes it runs unattended; grepping prose is how
	// checks quietly start matching nothing.
	//
	// --json is a GLOBAL flag, consumed into flagJSON before subcommand args are
	// collected -- scanning `args` for it here matches nothing and falls through
	// to human output without erroring, which is exactly the silent-no-op shape
	// this whole effort exists to eliminate.
	if flagJSON {
		out := map[string]any{
			"version":     stamp.Version,
			"commit":      stamp.Commit,
			"commit_time": stamp.Time,
			"dirty":       stamp.Dirty,
			"os":          stamp.OS,
			"arch":        stamp.Arch,
			"source":      stamp.Source,
			"go":          stamp.Go,
		}
		if d, err := openDB(); err == nil {
			defer d.Close()
			if v, err := d.SchemaVersion(); err == nil {
				out["schema"] = v
			}
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(out)
		return 0
	}

	fmt.Printf("ic %s\n", stamp.Version)

	// Say "unstamped" out loud rather than printing nothing. A missing line
	// reads as "there was nothing to say"; this binary genuinely cannot prove
	// where it came from, and an operator should see that.
	switch {
	case stamp.Commit == "":
		fmt.Printf("commit: unstamped (built without VCS info)\n")
	case stamp.Dirty:
		fmt.Printf("commit: %s-dirty (uncommitted changes at build time)\n", stamp.ShortCommit())
	default:
		fmt.Printf("commit: %s\n", stamp.ShortCommit())
	}
	// Go's vcs.time is the COMMIT timestamp, not when the binary was linked.
	// Calling it "built" would misdate every rebuild of an old commit.
	if stamp.Time != "" {
		label := "commit time"
		if stamp.Source == SourceLdflags {
			label = "built"
		}
		fmt.Printf("%-7s %s (%s)\n", label+":", stamp.Time, stamp.Source)
	}
	fmt.Printf("target: %s/%s %s\n", stamp.OS, stamp.Arch, stamp.Go)

	d, err := openDB()
	if err != nil {
		fmt.Printf("schema: unknown (no database)\n")
		return 0
	}
	defer d.Close()

	// The schema version describes the LOCAL DATABASE, not this binary. Two
	// machines reporting different schema versions have migrated to different
	// points; it says nothing about which build each is running. That
	// distinction cost a wrong diagnosis once already, so label it.
	v, err := d.SchemaVersion()
	if err != nil {
		fmt.Printf("schema: unknown\n")
	} else {
		fmt.Printf("schema: v%d (local database)\n", v)
	}
	return 0
}

func cmdHealth(ctx context.Context) int {
	d, err := openDB()
	if err != nil {
		slog.Error("health failed", "error", err)
		return 2
	}
	defer d.Close()

	if err := d.Health(ctx); err != nil {
		slog.Error("health failed", "error", err)
		return 2
	}

	fmt.Println("ok")
	return 0
}

func cmdSentinel(ctx context.Context, args []string) int {
	if len(args) == 0 {
		slog.Error("sentinel: missing subcommand", "expected", "check, reset, list, prune")
		return 3
	}

	switch args[0] {
	case "check":
		return cmdSentinelCheck(ctx, args[1:])
	case "reset":
		return cmdSentinelReset(ctx, args[1:])
	case "list":
		return cmdSentinelList(ctx)
	case "prune":
		return cmdSentinelPrune(ctx, args[1:])
	default:
		slog.Error("sentinel: unknown subcommand", "subcommand", args[0])
		return 3
	}
}

func cmdSentinelCheck(ctx context.Context, args []string) int {
	f := cli.ParseFlags(args)
	intervalSec, err := f.Int("interval", -1)
	if err != nil {
		slog.Error("sentinel check: invalid interval", "value", f.String("interval", ""))
		return 3
	}

	if len(f.Positionals) < 2 || intervalSec < 0 {
		fmt.Fprintf(os.Stderr, "ic: sentinel check: usage: ic sentinel check <name> <scope_id> --interval=<seconds>\n")
		return 3
	}

	d, err := openDB()
	if err != nil {
		slog.Error("sentinel check failed", "error", err)
		return 2
	}
	defer d.Close()

	store := sentinel.New(d.SqlDB(), nil)
	allowed, err := store.Check(ctx, f.Positionals[0], f.Positionals[1], intervalSec)
	if err != nil {
		slog.Error("sentinel check failed", "error", err)
		return 2
	}

	if allowed {
		fmt.Println("allowed")
		return 0
	}
	fmt.Println("throttled")
	return 1
}

func cmdSentinelReset(ctx context.Context, args []string) int {
	if len(args) < 2 {
		fmt.Fprintf(os.Stderr, "ic: sentinel reset: usage: ic sentinel reset <name> <scope_id>\n")
		return 3
	}

	d, err := openDB()
	if err != nil {
		slog.Error("sentinel reset failed", "error", err)
		return 2
	}
	defer d.Close()

	store := sentinel.New(d.SqlDB(), nil)
	if err := store.Reset(ctx, args[0], args[1]); err != nil {
		slog.Error("sentinel reset failed", "error", err)
		return 2
	}

	fmt.Println("reset")
	return 0
}

func cmdSentinelList(ctx context.Context) int {
	d, err := openDB()
	if err != nil {
		slog.Error("sentinel list failed", "error", err)
		return 2
	}
	defer d.Close()

	store := sentinel.New(d.SqlDB(), nil)
	sentinels, err := store.List(ctx)
	if err != nil {
		slog.Error("sentinel list failed", "error", err)
		return 2
	}

	for _, s := range sentinels {
		fmt.Printf("%s\t%s\t%d\n", s.Name, s.ScopeID, s.LastFired)
	}
	return 0
}

func cmdSentinelPrune(ctx context.Context, args []string) int {
	f := cli.ParseFlags(args)
	olderThan := f.String("older-than", "")
	if olderThan == "" {
		fmt.Fprintf(os.Stderr, "ic: sentinel prune: usage: ic sentinel prune --older-than=<duration>\n")
		return 3
	}

	dur, err := time.ParseDuration(olderThan)
	if err != nil {
		slog.Error("sentinel prune: invalid duration", "error", err)
		return 3
	}

	d, err := openDB()
	if err != nil {
		slog.Error("sentinel prune failed", "error", err)
		return 2
	}
	defer d.Close()

	store := sentinel.New(d.SqlDB(), nil)
	count, err := store.Prune(ctx, dur)
	if err != nil {
		slog.Error("sentinel prune failed", "error", err)
		return 2
	}

	fmt.Printf("%d pruned\n", count)
	return 0
}

func cmdState(ctx context.Context, args []string) int {
	if len(args) == 0 {
		slog.Error("state: missing subcommand", "expected", "set, get, delete, list, prune")
		return 3
	}

	switch args[0] {
	case "set":
		return cmdStateSet(ctx, args[1:])
	case "get":
		return cmdStateGet(ctx, args[1:])
	case "delete":
		return cmdStateDelete(ctx, args[1:])
	case "list":
		return cmdStateList(ctx, args[1:])
	case "prune":
		return cmdStatePrune(ctx)
	default:
		slog.Error("state: unknown subcommand", "subcommand", args[0])
		return 3
	}
}

func cmdStateSet(ctx context.Context, args []string) int {
	f := cli.ParseFlags(args)
	ttlStr := f.String("ttl", "")

	if len(f.Positionals) < 2 {
		fmt.Fprintf(os.Stderr, "ic: state set: usage: ic state set <key> <scope_id> [--ttl=<duration>] [@filepath]\n")
		return 3
	}

	key := f.Positionals[0]
	scopeID := f.Positionals[1]

	if err := state.ValidateKey(key); err != nil {
		slog.Error("state set failed", "error", err)
		return 2
	}

	var ttl time.Duration
	if ttlStr != "" {
		var err error
		ttl, err = time.ParseDuration(ttlStr)
		if err != nil {
			slog.Error("state set: invalid TTL", "error", err)
			return 3
		}
	}

	// Read payload from file or stdin
	var payload []byte
	var err error
	if len(f.Positionals) >= 3 && strings.HasPrefix(f.Positionals[2], "@") {
		filePath := f.Positionals[2][1:]
		// Validate file path is under CWD (same as --db validation)
		absFile, err := filepath.Abs(filePath)
		if err != nil {
			slog.Error("state set: invalid file path", "error", err)
			return 2
		}
		cwd, err := os.Getwd()
		if err != nil {
			slog.Error("state set: cannot determine working directory", "error", err)
			return 2
		}
		if !strings.HasPrefix(absFile, cwd+string(filepath.Separator)) {
			slog.Error("state set: file path must be under current directory", "path", filePath)
			return 2
		}
		payload, err = os.ReadFile(absFile)
		if err != nil {
			slog.Error("state set: cannot read file", "value", filePath, "error", err)
			return 2
		}
	} else {
		payload, err = io.ReadAll(os.Stdin)
		if err != nil {
			slog.Error("state set: cannot read stdin", "error", err)
			return 2
		}
	}

	payload = []byte(strings.TrimSpace(string(payload)))

	if err := state.ValidatePayload(payload); err != nil {
		slog.Error("state set failed", "error", err)
		return 2
	}

	d, err := openDB()
	if err != nil {
		slog.Error("state set failed", "error", err)
		return 2
	}
	defer d.Close()

	store := state.New(d.SqlDB())
	if err := store.Set(ctx, key, scopeID, json.RawMessage(payload), ttl); err != nil {
		slog.Error("state set failed", "error", err)
		return 2
	}

	return 0
}

func cmdStateGet(ctx context.Context, args []string) int {
	if len(args) < 2 {
		fmt.Fprintf(os.Stderr, "ic: state get: usage: ic state get <key> <scope_id>\n")
		return 3
	}

	if err := state.ValidateKey(args[0]); err != nil {
		slog.Error("state get failed", "error", err)
		return 2
	}

	d, err := openDB()
	if err != nil {
		slog.Error("state get failed", "error", err)
		return 2
	}
	defer d.Close()

	store := state.New(d.SqlDB())
	payload, err := store.Get(ctx, args[0], args[1])
	if err != nil {
		if err == state.ErrNotFound {
			return 1
		}
		slog.Error("state get failed", "error", err)
		return 2
	}

	fmt.Println(string(payload))
	return 0
}

func cmdStateDelete(ctx context.Context, args []string) int {
	if len(args) < 2 {
		fmt.Fprintf(os.Stderr, "ic: state delete: usage: ic state delete <key> <scope_id>\n")
		return 3
	}

	if err := state.ValidateKey(args[0]); err != nil {
		slog.Error("state delete failed", "error", err)
		return 2
	}

	d, err := openDB()
	if err != nil {
		slog.Error("state delete failed", "error", err)
		return 2
	}
	defer d.Close()

	store := state.New(d.SqlDB())
	deleted, err := store.Delete(ctx, args[0], args[1])
	if err != nil {
		slog.Error("state delete failed", "error", err)
		return 2
	}

	if deleted {
		fmt.Println("deleted")
	} else {
		fmt.Println("not found")
	}
	return 0
}

func cmdStateList(ctx context.Context, args []string) int {
	if len(args) < 1 {
		fmt.Fprintf(os.Stderr, "ic: state list: usage: ic state list <key>\n")
		return 3
	}

	if err := state.ValidateKey(args[0]); err != nil {
		slog.Error("state list failed", "error", err)
		return 2
	}

	d, err := openDB()
	if err != nil {
		slog.Error("state list failed", "error", err)
		return 2
	}
	defer d.Close()

	store := state.New(d.SqlDB())
	ids, err := store.List(ctx, args[0])
	if err != nil {
		slog.Error("state list failed", "error", err)
		return 2
	}

	for _, id := range ids {
		fmt.Println(id)
	}
	return 0
}

func cmdStatePrune(ctx context.Context) int {
	d, err := openDB()
	if err != nil {
		slog.Error("state prune failed", "error", err)
		return 2
	}
	defer d.Close()

	store := state.New(d.SqlDB())
	count, err := store.Prune(ctx)
	if err != nil {
		slog.Error("state prune failed", "error", err)
		return 2
	}

	fmt.Printf("%d pruned\n", count)
	return 0
}

func cmdCompat(ctx context.Context, args []string) int {
	if len(args) == 0 {
		slog.Error("compat: missing subcommand", "expected", "status, check")
		return 3
	}

	switch args[0] {
	case "status":
		return cmdCompatStatus(ctx)
	case "check":
		return cmdCompatCheck(ctx, args[1:])
	default:
		slog.Error("compat: unknown subcommand", "subcommand", args[0])
		return 3
	}
}

// legacyPatterns maps intercore keys to their legacy temp file glob patterns.
var legacyPatterns = map[string]string{
	"dispatch":          "/tmp/clavain-dispatch-*.json",
	"stop":              "/tmp/clavain-stop-*",
	"compound_throttle": "/tmp/clavain-compound-last-*",
	"drift_throttle":    "/tmp/clavain-drift-last-*",
	"handoff":           "/tmp/clavain-handoff-*",
	"autopub":           "/tmp/clavain-autopub*.lock",
	"catalog_remind":    "/tmp/clavain-catalog-remind-*.lock",
	"discovery_brief":   "/tmp/clavain-discovery-brief-*.cache",
}

func cmdCompatStatus(ctx context.Context) int {
	d, err := openDB()
	if err != nil {
		// DB not available — show legacy-only status
		fmt.Println("KEY\t\t\tLEGACY\tDB")
		for key, pattern := range legacyPatterns {
			matches, _ := filepath.Glob(pattern)
			legacyExists := len(matches) > 0
			fmt.Printf("%-20s\t%s\t%s\n", key, boolStr(legacyExists), "n/a")
		}
		return 0
	}
	defer d.Close()

	store := state.New(d.SqlDB())
	fmt.Println("KEY\t\t\tLEGACY\tDB")
	for key, pattern := range legacyPatterns {
		matches, _ := filepath.Glob(pattern)
		legacyExists := len(matches) > 0
		ids, _ := store.List(ctx, key)
		dbExists := len(ids) > 0
		fmt.Printf("%-20s\t%s\t%s\n", key, boolStr(legacyExists), boolStr(dbExists))
	}
	return 0
}

func cmdCompatCheck(ctx context.Context, args []string) int {
	if len(args) < 1 {
		fmt.Fprintf(os.Stderr, "ic: compat check: usage: ic compat check <key>\n")
		return 3
	}

	d, err := openDB()
	if err != nil {
		slog.Error("compat check failed", "error", err)
		return 1
	}
	defer d.Close()

	store := state.New(d.SqlDB())
	ids, err := store.List(ctx, args[0])
	if err != nil {
		slog.Error("compat check failed", "error", err)
		return 2
	}

	if len(ids) > 0 {
		fmt.Printf("%s: %s scope(s) in DB\n", args[0], strconv.Itoa(len(ids)))
		return 0
	}
	fmt.Printf("%s: not in DB\n", args[0])
	return 1
}

func boolStr(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}
