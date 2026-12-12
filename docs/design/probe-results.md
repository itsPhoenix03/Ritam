# Probe results

The phase-0 probes are defined in the design's `00-phase0-probes.md`. That
file lives in the design folder next to this repository; see
`docs/status.md`. Work packages read the branch recorded here before they
build on a probe (design README §1, rule 4).

| Probe | Date | Versions (claude / codex / ritam / OS) | Branch | By |
|---|---|---|---|---|
| P-04 | 2026-12-13 | not needed / not needed / 0973c6d, go1.26.4 / Windows 11 26200 | A for Go, Node, npm, Python and git.exe; no MSYS2 program (Git Bash and its Unix tools) runs at low integrity (second row) | Claude Code |
| P-15 | 2026-12-12 | not needed / not needed / 7568a99, go1.26.4 / Windows 11 26200 | FTS5 with `bm25` | Claude Code |
| P-16 | 2026-12-12 | not needed / not needed / 7568a99 / Windows 11 26200 | Plain copy (NTFS), no `lanes.share` | Claude Code |
| P-17 | 2026-12-12, step 3 2026-12-13 | not needed / not needed / 7568a99 / Windows 11 26200 | Steps 2 and 3 recorded; step 1 has no data here | Claude Code |

Not run yet:

- P-01 to P-03 and P-06 to P-14 start the real `claude` or `codex` CLIs,
  which costs money. Each one waits for the owner's approval.

## P-04

Evidence (the plan's steps, in PowerShell as a normal user; the
low-integrity `cmd` wrote its own output into the low-labelled work
folder):

    whoami /groups: Mandatory Label\Low Mandatory Level  S-1-16-4096
    == write-outside   Access is denied.
    == write-inside    ok
    == registry        ERROR: Access is denied.
    == schtasks        ERROR: The system cannot find the path specified.
    == go              go version go1.26.4 windows/amd64
                       ...\ritam-p04\work\gocache
    == go-build        built
    == bash            bash.exe: *** fatal error -
                       NtCreateDirectoryObject(\BaseNamedObjects\
                       msys-2.0S5-1888ae32e00d56aa): 0xC0000022
    == node            v18.18.0
    == npm             9.8.1
    == python          Python 3.13.7
    == python-tempdir  ...\ritam-p04\work\tmp
    == cmake, cl       not installed on this machine
    clean-up: no outside file, no HKCU\Software\RitamP04, no RitamP04
    task; the probe folder was removed

Evidence, follow-up (the same set-up, Git for Windows' own tools):

    == ls    ls.exe: *** fatal error - NtCreateDirectoryObject(...): 0xC0000022
    == grep  grep.exe: *** fatal error - NtCreateDirectoryObject(...): 0xC0000022
    == cat   cat.exe: *** fatal error - NtCreateDirectoryObject(...): 0xC0000022
    == git   git version 2.35.1.windows.2

Notes:

- The premise holds: a process started from a low-labelled executable
  runs at low integrity. It could not write outside its folder, into
  HKCU, or make a scheduled task, and it could write inside.
- With the plan's redirections, Go builds, and Node, npm and Python run.
  Python's temporary folder follows `TEMP`. These match `01` §5.5.
- Git Bash (bash 4.4.23 from Git for Windows 2.35.1) dies as it starts:
  its MSYS2 runtime is denied creating a named-object folder in
  `\BaseNamedObjects`. That happens before any file is opened, so no
  redirection can help, and no setting was found that moves the
  object. The follow-up shows the same for every MSYS2 program: `ls`,
  `grep` and `cat` from Git for Windows die the same way, while the
  native `git.exe` runs. By the decision table's second row, Git Bash
  and Git for Windows' Unix tools are not supported at low integrity,
  and ritam reports "sandbox: bash cannot run at low integrity".
- This matters for S-B2 and S-B4. On native Windows, Claude Code's Bash
  tool runs commands with Git Bash (P-03 confirms the shell), and the
  commands agents run there mostly use those Unix tools. A rewritten
  Bash call therefore cannot run its command text inside the
  low-integrity sandbox with the tools that are installed. It is an
  owner decision, recorded in `docs/status.md`. Options, none tried
  here:
  - native builds of the shell and the Unix tools, such as busybox-w32
    (one program with `sh`, `ls`, `grep`, `sed` and more);
  - ritam interpreting the command text itself with `mvdan.cc/sh`,
    already a dependency, which covers the shell but not `ls` or `grep`,
    so it needs native tools as well;
  - the AppContainer backend (S-D1), not tested with MSYS2 and likely
    to meet the same named-object rule;
  - leaving Claude agents on native Windows without a sandbox for Bash,
    as today, so they cannot be builders there.
- The plan's `probe.cmd` stops after `npm -v`, because npm is
  `npm.cmd`, a batch file, and a batch file run without `call` does not
  return. Python, cmake and cl were run in a second script that uses
  `call npm -v`.
- The copied `cmd.exe` cannot find its message file, so for a missing
  program it prints the system's text for code 9009, "DNS server not
  authoritative for zone.", instead of "is not recognized". cmake and cl
  are not on this machine's PATH at normal integrity either.
- schtasks gave "The system cannot find the path specified." rather
  than "Access is denied". The task did not exist afterwards.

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

Notes: the resumed turn is 4,297 bytes, as `03` §2 says.

Evidence, step 3 (the replay benchmark, every switch off; there are no
switches yet; `go test ./internal/bench -run TestReplay -v`). The
fixtures are made up, not taken from real runs: there were none to take.

    fixture                   turns  per turn  prompt bytes  median resumed  est. tokens
    one-question                  3      1.00        13,329           4,401        3,418
    implement-review-decide       7      1.00        31,666           4,413        8,119
    three-agent-deliberation      7      1.14        27,180           3,537        6,969
    long-session                 61      1.00       257,282           4,261       65,970

    long-session by section: rules 48,180, write_rules 58,620,
    type_guide 36,663, reply_format 25,162, board 25,356,
    framing 16,348, task 12,141, incoming 10,030, example 8,443,
    address 6,362, identity 5,223, opening 4,754

Notes:

- "per turn" is the messages each turn carried. Estimated tokens are
  bytes divided by 3.9; the benchmark has no tokenizer.
- In the long session, the standing rules, write rules, reply format,
  type guide and example are 177,068 of 257,282 bytes (69%); what
  arrived is 10,030 (3.9%).
- Step 1 still has no data. Once a database with turns recorded by this
  version exists, `ritam stats` prints those figures and the KPIs, and
  `go test ./internal/bench -run TestReplayDB -v -db <copy> -task <id>`
  replays one of its tasks. The context window is read from
  `modelUsage[*].contextWindow`, which P-09 has not yet confirmed.

Evidence, step 3 after M1 (2026-12-13), every switch on against every
switch off; the only switch is `communication.shortIds`:

    fixture                   prompt bytes off -> on   median resumed off -> on
    one-question                 13,329 -> 13,584          4,401 -> 4,486
    implement-review-decide      31,666 -> 32,261          4,413 -> 4,498
    three-agent-deliberation     27,180 -> 27,741          3,537 -> 3,622
    long-session                257,282 -> 262,519         4,261 -> 4,347

Notes: short ids cost about 85 bytes a turn, nearly all of it the
reply-format line that says how to cite one (long session: reply_format
25,162 -> 29,981, incoming 10,030 -> 10,448). The fixtures' replies use no
re= or refs=, so the replay measures the cost and not what the ids save.
