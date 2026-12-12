# Compare a run across clients

Use `ic run handoff` when a second terminal or agent takes over inspection of an active project run. Both clients must see the **same checkout, project database and policy bytes**. Keep the project stationary during each observation. Use a trusted repository, local Git configuration, executable search path and database.

From the clean project root, pass the run ID and the policy file you intend to use. Include every external gate that remains open. For example, a first client can record a pending review and sign-off.

```sh
ic --json --db=.clavain/intercore.db run handoff "$RUN_ID" \
  --policy="$POLICY" --open-gate=review --open-gate=sign-off
```

Check for `status=observed`. Send the run ID, `digest` and gate list through a trusted channel. Retain the original source records separately. On the receiving client, use the independently recorded digest as `PIN`.

```sh
ic --json --db=.clavain/intercore.db run handoff "$RUN_ID" \
  --policy="$POLICY" --expect="$PIN" \
  --open-gate=sign-off --open-gate=review
```

A `matched` result means the receiver recomputed the same snapshot. Generating a new pin at the destination would defeat the comparison. Both `permissions` and `acceptance` are always false. The command cannot resume a run, dispatch work, evaluate a gate or authorize a transition. Verify the underlying evidence and perform the normal routing, review and gate checks before acting. A later write can invalidate any observation.

## Inputs and output

- The global `--db` must precede `run`. Supply an existing Git-ignored regular `.db` file in the checkout with the current schema. Use a regular, nonempty policy file of at most 4 MiB. Neither file may be a symlink. A policy hash identifies bytes only. A matching hash says nothing about eligibility or policy validity.
- Use an eight-character lowercase alphanumeric run ID. The stored project must be an absolute path resolving to the checkout root. Tracked changes and visible untracked files invalidate the binding. Ignored files are outside the Git comparison.
- Each optional `--open-gate` is a unique, nonsecret label of 1 to 64 lowercase ASCII letters, digits or hyphens. Up to 64 are sorted before comparison. Omitting one on the receiver changes the digest. A gate missing from the original list cannot be inferred.
- The digest is the lowercase SHA-256 of the compact Go JSON encoding of the typed `ic.run-handoff/v2` snapshot. Treat it as opaque and compare with `--expect`. A v1 pin requires a fresh observation at the authoritative checkout. SHA-256 provides change detection. It supplies neither authentication nor confidentiality. A reader can guess short values and confirm their hashes. Protect the output as project data.

| Exit | Status | Meaning |
| --- | --- | --- |
| 0 | `observed` | Captured without an expected digest |
| 0 | `matched` | Recomputed the supplied digest |
| 1 | `unverified` | Run, project, checkout or digest did not match |
| 2 | `unavailable` | Required data could not be read or interpreted |
| 3 | `invalid-arguments` | Invalid handoff arguments |

## What is covered

`binding` records HEAD and fingerprints of the canonical Git common directory and worktree paths. The snapshot includes the database path fingerprint, policy hash, run ID, whole run row hash and current phase index. Git and policy observations bracket the read. The SQLite connection is read-only and uses one transaction. SQLite can still create shared memory or write-ahead log sidecar files.

`checkout_sha256` binds the run ID to the device and inode of the worktree root, Git common directory and Git directory, in that order. A new clone at the old path invalidates the pin when those values differ. A linked worktree changes the path binding. A missing directory, unsupported system or zero inode makes the observation unavailable.

Use this comparison within one stable Unix filesystem view. Remounting can change device numbers. Inode reuse and identical numbers on different machines can hide a replacement. Verify where the checkout lives independently. The digest cannot attest to a machine or prove that a database has never been restored.

`evidence` contains row counts and ordered row hashes. Artifacts use newest-first order, breaking ties by descending SQLite row ID just like the runtime receipt lookup. Upstream runs use creation order with row ID as a tiebreaker. Other groups use their table's primary key.

| Inputs | Coverage |
| --- | --- |
| Activity, reviews and routes | Phase, review and dispatch events, dispatch terminals and routing decisions linked by run ID |
| Agent and artifact checks | Run agents and artifact records, including recorded content hashes |
| Verdict and budget checks | Dispatches scoped to the stored verdict scope or the run ID |
| Child dependencies | Incoming project dependencies and upstream runs in the same portfolio |

`routes` links routing row numbers, row hashes and available dispatch fingerprints. A stored policy digest can be `same`, `different` or `unknown`. Neither missing attribution nor different policy bytes become an approval through comparison.

`transitions` names the check and tier for each indexed phase pair. Phase names are hashed. Stored rules take precedence, including an explicit legacy empty map. `default-unless-spec` describes built-in checks if no caller spec supersedes them. Injected checks include budget, upstream and required terminal runtime evidence. An inherited tier still needs the live priority. The snapshot cannot establish the caller's spec, priority, calibration or bypass settings.

The handoff rejects stored JSON `null`, unknown check names and incomplete nonempty rule maps with exit 2, even if a legacy store loader can decode them. A SQL NULL indicates no stored rules.

`external_coverage` stays `unknown`. The snapshot covers the run metadata and artifact records used to select the latest active `runtime-evidence/v1` receipt. The runtime gate must still verify that file and its environment. File contents, fresh tests, service state, reviewer independence and external approvals require separate verification. No input file is executed as a policy or receipt.
