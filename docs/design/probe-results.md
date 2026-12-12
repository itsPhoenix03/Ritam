# Probe results

The phase-0 probes are defined in the design's `00-phase0-probes.md`. That
file lives in the design folder next to this repository; see
`docs/status.md`. Work packages read the branch recorded here before they
build on a probe (design README §1, rule 4).

| Probe | Date | Versions (claude / codex / ritam / OS) | Branch | By |
|---|---|---|---|---|
| P-15 | 2026-12-12 | not needed / not needed / 7568a99, go1.26.4 / Windows 11 26200 | FTS5 with `bm25` | Claude Code |
| P-16 | 2026-12-12 | not needed / not needed / 7568a99 / Windows 11 26200 | Plain copy (NTFS), no `lanes.share` | Claude Code |
| P-17 | 2026-12-12 | not needed / not needed / 7568a99 / Windows 11 26200 | Step 2 recorded; step 1 has no data here | Claude Code |

Not run yet:

- P-04 needs a quiet moment. It creates low-integrity processes and tries
  to make a scheduled task, which must fail.
- P-01 to P-03 and P-06 to P-14 start the real `claude` or `codex` CLIs,
  which costs money. Each one waits for the owner's approval.

## P-15

Evidence (`go test ./internal/storage -run TestProbeFTS5 -v`, with the
probe's temporary test, deleted afterwards):

    === RUN   TestProbeFTS5
        fts5_probe_test.go:32: logout cookie -0.000
    --- PASS: TestProbeFTS5 (0.01s)
    PASS
    ok  	ritam/internal/storage	0.080s

Notes: the virtual table was created with the `porter unicode61` tokenizer,
and the `MATCH` query ranked its row with `bm25()`. The score is close to
zero because the table holds two rows. This selects the first branch: M7
uses FTS5 with `bm25`.

## P-16

Evidence (PowerShell, workspace on drive D):

    DriveLetter     : D
    FileSystem      : NTFS
    FileSystemType  : NTFS
    fsutil devdrv query D:  ->  Error 5: Access is denied (needs an administrator)
    workspace (excluding .ritam node_modules .git build): 416 files, 32.2 MB
    robocopy took 1.04 s, copied 416 files; the copy was removed afterwards

Notes:

- NTFS has no block cloning, and a Dev Drive is ReFS, so the volume is
  not one. This selects the NTFS branch: S-C1 copies files plainly.
- The copy took well under 10 s, so S-C1 does not need `lanes.share`.
- The sample workspace was this repository. Re-run the probe on a large
  real project before S-C1 if its copy may take longer.

## P-17

Evidence, step 1: there is no usage history on this machine. The app home
(`%LOCALAPPDATA%\ritam`) holds only `projects.json` and logs, and no
database. The only database found is this repository's own
`.ritam/ritam.db`, 4 KB from 2026-10-18, with no turns. Run step 1 again
on a machine with real task history before M0's acceptance compares
against it.

Evidence, step 2 (golden prompt sizes in bytes,
`internal/agents/core/testdata/prompts`):

    authority_opening.golden 5028
    combined_turn_notice.golden 4952
    knowledge_turn.golden 4473
    rebuilt_session.golden 4161
    resumed_turn.golden 4297
    supporting_first_contact.golden 3948
    total: 26859 bytes in 6 files

Notes: the resumed turn is 4,297 bytes, as `03` §2 says. Step 3 waits for
M0's replay benchmark.
