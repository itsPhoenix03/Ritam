# Review fixes and design: status on 2026-12-13

A snapshot for picking the work up later. Nothing below changes how
Ritam works; it records where the work stands.

## Where the plans live

The plans are folders next to this repository, not in git:

- `code-review-fixes/code-review-fixes/`: the fix plan from the full
  code review, 99 items in waves G, P0, P1, P2 and P3. Its README has
  the waves, the lanes and the rules each fix follows.
- `design/design/`: the feature design (tracks S, R and M), 48 work
  packages, the phase-0 probes and invariants I1 to I17.
- `command-review-20261122T062104Z-1-001/command-review/`: the parsing
  guide `command-parsing.md` and the plan's copy of
  `harmful-commands.yaml`. Several fixes updated both. Those updates
  exist only on the machine that made them, so copy the folder along.

Agreed scope: review wave 0 (G), wave 1 (P0) and wave 2 (P1), then the
design. P2 and P3 are not in scope for now.

## Progress

About 75% of the agreed scope is done by effort. Waves 0 to 2 of the
review fixes are done, apart from the steps that need a paid live run
or a manual check by the owner (below). The design, which is most of
what remains, has started: S-A1 to S-A4, S-B1 to S-B3, S-B5, S-C1 to
S-C3, M0 to M4, M5b, M5c, M5e, M7, R-A1 to R-A3, R-B1 to R-B5, R-C1
to R-C3, R-D1 and R-D4 are on `dev`. R-E1, R-C4, S-C4, S-C5, S-D2,
S-D3 and S-D5 are being built in their own worktrees; "Next work
packages" below says what can start.

Effort is counted with the plans' own sizes, at the middle of each
range (XS 2 hours, S 1 day, M 3 days, L 7.5 days): the review fixes in
scope (G, P0 and P1) come to about 114 days, all done, and the
design's 52 work packages to about 198, of which about 120 are done.
Of the 25% left, about 11 points can be built now and about 14 wait
on a paid probe or an owner decision. Earlier versions of this report added
about a point per work package and counted 48 of them, which read
about 7 points high.

| Part | State |
|---|---|
| Wave 0 (G) | done |
| Wave 1 (P0), lanes A to G | done |
| Wave 2 (P1), lanes A to G | done |
| Wave 2, lane H (review engine) | done |
| Wave 2, lane I (TUI) | done; TUI-06 step 2 is P2 and waits on STO-17 |
| Design, 52 work packages (13 L, 31 M, 8 S; M9 is design only) | S-A1 to S-A4, S-B1 to S-B3, S-B5, S-C1 to S-C3, M0 to M4, M5b, M5c, M5e, M7, R-A1 to R-A3, R-B1 to R-B5, R-C1 to R-C3, R-D1 and R-D4 done; R-E1, R-C4, S-C4, S-C5, S-D2, S-D3 and S-D5 in progress |

## Done: one commit per item, on `dev`

Each commit's body says what was wrong, what changed, what differs
from the review and why, and ends with the review item and a `Verify:`
line (tests, race, vet on Windows, Linux and macOS, mutants killed).

| Commit | Item | Title |
|---|---|---|
| ec697a8 | HYG-03, step 1 | Keep text files LF in every checkout |
| 7b00e90 | HYG-03, steps 3 and 4 | Format the five files gofmt flagged |
| 4a8950c | HYG-02 | Tidy go.mod: mvdan.cc/sh is a direct dependency |
| d5f65db | HYG-04 | Ignore editor settings and local scratch folders |
| f6c76ef | HYG-08, first result | Lock the end-to-end test's event list against concurrent publishers |
| b3634b3 | HYG-01 and HYG-08 | Build, vet and test every push on Windows and Linux |
| 09b086d | STO-02 | Keep approved project hooks checked and protected through start-up |
| ce76d8c | STO-03 | Keep a project's id from naming folders outside the app home |
| ec90360 | STO-12 | Keep a project's hidden folder out of git |
| cda25c1 | STO-01 | Open exactly the database file a project's path names |
| 61482f7 | STO-05 and STO-15 | Close three ways a project's settings loosened what the user set |
| ae2a3cc | APP-01 steps 1-3 | Refuse model and agent names a shell or a path could misread |
| 44dad05 | APP-02 | Count a sandbox verdict only for the CLI version it was measured on |
| d18123e | APP-03 | Pass the sandbox check only when the outside write was attempted |
| 4f6c117 | AGT-01 | Never take an agent's version of a protected file as restored |
| d24d1ea | AGT-08 | Quote framing lines in the knowledge attached to a prompt |
| 9df57c9 | ORC-01 | Keep a paused task's queued messages when its run fails |
| 2a6554e | ORC-02 and ORC-03 | Match late usage reports and failures to the turn they belong to |
| beedb0c | REV-19a | Pin every known review bypass in a corpus with its own severity |
| 872f768 | REV-14 | Stop the command parser panicking on remote commands and odd flags |
| 7171a2a | REV-13 | Refuse a call too large to check instead of asking about it |
| d7e989b | REV-05 | Bind PowerShell arrays and common aliases where PowerShell does |
| 8faa2f2 | REV-02 | Bind what a PowerShell pipe brings to the cmdlet it feeds |
| c3bfe36 | REV-07 | Skip powershell.exe's short options the way psExeFlags reads them |
| 5c34fac | REV-06 | Read PowerShell's Unicode dashes as "-" and run ". Command" |
| 1de2428 | REV-04 | End cmd command names where cmd.exe does, and read cmd /c glued to code |
| 82dc9cb | REV-01 | Read shell options that take a value, so the -c code is what is checked |
| 0ae2929 | TUI-11, steps 1 and 2 | Benchmark the TUI on a task that looks like real work |
| 7a12111 | TUI-01 | Answer tool-call approvals only with keys meant for them |
| 326e0b3 | TUI-04 | Count keys queued behind a slow frame as part of the paste |
| f65d04f | TUI-07 | Close questions and hold p, r and R when a sentence is typed |
| 0e0a03f | TUI-11, step 5 | Write down the manual check of the key gate before a release |
| 9b7196c | STO-04 | Pin a project hook's whole hooks folder, and guard it |
| 4badf61 | APP-01 | Hold a project's team.json recruits until approved on this machine |
| b48d476 | APP-11a | Drop session ids a CLI could misread from sessions.json |
| afc96a6 | STO-06a | Check a snapshot before a restore replaces anything, and roll back |
| 70e8c3a | STO-06b | Always keep a copy before a restore, and skip it for restore latest |
| 84e8b94 | STO-09 | Keep each kind of safety snapshot apart when pruning, name in UTC |
| 9e32372 | STO-06c | Restore only the files an archive should hold, and keep a copy first |
| d8b6174 | STO-07 | Redact secrets from every log attribute, not only strings |
| 394c23a | AGT-02, AGT-06 and AGT-11 | End a turn when its CLI exits, not when the last pipe closes |
| 16f68e8 | AGT-04 and AGT-10 | Start every program through one launcher that keeps cmd.exe out |
| 71c86b8 | APP-04, steps 1 and 2 | Guard the sandbox check's CLI and prove the checks end on time |
| 8a52378 | APP-07 | Make a lowered access level reach running turns, and lock info() |
| 1170c60 | APP-04, step 3 | Hold the sandbox check to its own command through ritam's hook |
| 4ec9efb | AGT-03 | Keep the file guard's writes out of links swapped in for folders |
| 4e1689a | STO-10a | Wait a moment for a reader before replacing a file on Windows |
| bec1579 | AGT-05 | Keep changes made between turns and other ritams' recorded writes |
| bd180b4 | APP-05 | Run imported Claude Code hooks with Git Bash and report their failures |
| db1ebfd | ORC-05 | Count a pending retry as work in flush, the chase and the follow-up |
| f3ad3a0 | ORC-06 | Put dropped agents back on the task when it is followed up |
| 30d00df | ORC-13 | Pause a task whose run never began as NOT STARTED at start-up |
| 855f86f | ORC-08 | Never let an agent's message move a paused or ended task |
| d405847 | ORC-10 | Give up on an agent whose replies are refused twice in a row |
| 76134f9 | ORC-04 | Take over a task whose run is winding down instead of standing down |
| ac2e641 | REV-10 | Follow links and junctions when the review places a path |
| e6769ca | REV-03 | Judge a wildcard path by its whole pattern, not its folder |
| 3d2b27f | REV-11 | Read Win32 namespace paths as the files they name |
| c2b2837 | REV-08 | Parse shell code fed through stdin or a process substitution |
| 3fcb09d | REV-15 | Parse the code a shell named only by a variable is handed |
| 39d89cb | TUI-03, step 2 | Wrap long words in time linear in their length |
| 94e65d1 | REV-17 | Judge MCP tool paths by the tool's verb and scan what MCP tools write |
| d949d68 | REV-19, part b | Fuzz the command parser and keep map order out of its facts |
| b8437a8 | REV-16 | Read rimraf, trash and moving copies as deletes, -WhatIf as a preview |
| 182fb40 | REV-09 | Parse code kept in script blocks, aliases and traps where it is written |
| 2ddd99b | TUI-02 | Show the human the whole tool call before y can allow it |
| 8ac516c | TUI-03, steps 3-6 | Keep what the TUI derives from history between frames |
| d31b5d9 | REV-12 | Follow env -C, sudo -D, chroot and CDPATH to where a command runs |
| 6df0eac | REV-12, mutation check | Test the folder cases the working-folder mutation check let through |
| 53f0bcb | new, decision 6 | Take the word after a PowerShell "-Name:" as the parameter's value |
| 45b470f | new, decision 6 | Read curl.exe in PowerShell as curl, not the Invoke-WebRequest alias |
| 1fd92e8 | TUI-03, steps 3-6, mutation check | Test each decision the TUI's view cache makes |
| 3aae9c9 | TUI-06, step 1 | Load the task at most once at a time for events |
| af60df3 | TUI-05 | Queue the TUI's events so publishing never waits for it |

REV-12's mutation check ran all 92 mutants: 89 were killed and 3 are
argued equivalent in 6df0eac's body. TUI-03 steps 3 to 6 had 59
mutants, all killed after 1fd92e8 added the tests that were missing.

## Design work packages on `dev`

Each body ends with `Design WP <id> (design/<doc> §x). I1-I17 checked.`
and a `Verify:` line. The design is in the `design/design/` folder.
Storage migrations are numbered by their place in the list: S-A3 took
5, M0 6, M1 7, M2 8, R-C3 9, S-C1 10, R-B4 11 and M7 12, so the next
work package that adds one takes 13. M0, M1, R-C3 and R-B4 were written
lower and renumbered when merged.

| Commit | WP | Title |
|---|---|---|
| b7eed57 | S-A1 | Add a content-addressed blob store for change capture |
| 304732c | S-A2 | Snapshot the workspace and compare snapshots for change capture |
| ef072ff | S-B1 | Add the sandbox core: profiles, backends, the manager and its settings |
| 7760ef0 | S-B3 | Add ritam sandbox exec and the tickets that bind commands to sandboxes |
| 2434df2 | S-A3 | Record what each agent turn changes in the workspace as a change set |
| 8142518 | S-A4 | Show a change set as a patch and revert it through a journal |
| af1db76 | S-B2 | Add the Windows low-integrity sandbox backend |
| c5e8375 | M0 | Measure every turn's prompt, add ritam stats and a replay benchmark |
| 5fa6343 | M1 | Add short message ids and the re=, change= and refs= header keys |
| dde285f | R-A1 | Check a change set's added lines for secrets through the review rules |
| d4f97f4 | R-B1 | Limit what reviewers and observers send, and keep them read-only |
| 01759ae | S-B5 | Finish the sandbox environment and stop agents sending planted secrets |
| 2fed02a | R-A2 | Add the catalogue of automated checks on a change set |
| 36341b8 | R-C1 | Configure verification commands and hold a project's until approved |
| 8e4a5ef | R-A3 | Check every captured change set and act on what the checks find |
| 250d3eb | R-A3, R-C1 | Give the change checks the paths the verification relies on |
| 20c1132 | R-B2 | Give each task a review policy and roles of its own |
| 72fbec4 | R-D1 | Follow the scripts npm, pnpm, yarn, bun, make and just run |
| bd213a8 | R-C2 | Run a verification command in the sandbox and condense its output |
| 8edc880 | R-B3 | Let the orchestrator ask an agent to review a change set |
| 0b758ab | M2 | Let a message that asks nothing wait for its recipient's next turn |
| dff3ae6 | M2, R-B3 | Count a review request among the types that wake their recipient |
| 0a072e7 | M5e | Tell an agent with no memory of its task where the task stands |
| 264dceb | R-C3 | Verify each change set and the workspace before a decision |
| 30895c8 | M5b | Show each agent only what changed on the team board since its last |
| e0db55d | S-C1 | Add the lane manager: each agent's private copy of the workspace |
| a1c22a4 | R-B4 | Bind reviews to change sets and hold decisions for their gates |
| a55a38f | M3 | Record a pure acknowledgement and deliver it to nobody |
| f8eadc7 | M4 | Hand a recipient a sender's whole reply in one turn |
| c1d60c2 | M5c | Show an agent's session each knowledge entry only once |
| 5bf2dd0 | S-A2, fix | Read again a file written just before the snapshot it reuses |
| 57ec7d7 | S-C2 | Run each agent that writes in its own lane |
| 8a991bd | R-D4 | Read PowerShell a second time with PowerShell's own parser (opt-in) |
| 3412dd6 | R-B5 | Choose reviewers for each change set and ask them itself |
| 3a574c6 | S-C3 | Land a lane's approved change in the workspace, merged three ways |
| a63b460 | S-C3, test fix | Wait for the lane's turn to end before landing in the wiring test |
| f8827af | M7 | Rank the knowledge a delivery is shown by a full-text index |

## Next work packages

In progress, each in its own worktree: R-E1 then R-C4, S-C4 then
S-C5, and S-D2, S-D3 and S-D5. By the design's dependencies
(`design/design/README.md`):

- Can start now, about 11% of the scope with the work in progress:
  R-E1, R-C4, M5d, S-C4, S-C5, R-E2 (after R-E1), S-D1, S-D2, S-D3
  and S-D5. S-D1 changes the access rights of toolchain folders
  in the user's profile, so it starts only with the owner's go-ahead.
  S-D2 and S-D3 can only be vetted on this machine; their tests need
  Linux and macOS.
- Waiting on a paid probe or an owner decision, about 14% of the
  scope: S-B4 (P-01 to P-03 and decision 10), then S-B6 and R-D2
  after it; S-B7 (P-06, P-13, P-14); S-D4 (P-12); R-D3 (P-11); M5a
  (P-07, P-13), then M6 (also P-08, P-09); M8 (P-11, P-13).

## Still to do in wave 2

Nothing. TUI-06 step 2, which reads only the new rows, is P2 and waits
on STO-17's incremental reads; P2 is not in the agreed scope.

## Waiting on a decision from the owner

1. REV-11's raw-device read rule also refuses harmless device checks:
   `ls /dev/tty*`, `test -e /dev/kvm`, serial tools such as
   `esptool.py --port /dev/ttyUSB0`, and on Windows
   `Test-Path \\.\pipe\docker_engine`. Proposal: drop `list` from the
   rule and exempt serial and GPU device families, but not `/dev/pts`.
2. Since REV-03, a bare `*` at the workspace root reaches `ritam.yaml`,
   so `grep foo *` and `cat *` there are refused by
   `tamper.ritam-state-read`. Proposal: take `ritam.yaml` out of that
   read rule and keep it protected for writes.
3. Code known only at run time, handed to a shell named by a variable
   or to `source`, is not refused: `$SHELL -c "$CMD"` and
   `& $exe -EncodedCommand $x` only ask, and
   `some-tool | source /dev/stdin` passes, while `bash -c "$CMD"` is
   refused. Proposal: extend `obf.shell-dynamic-script` to them.
4. REV-17:
   - keep or drop the widened `seq.write-then-run` (it now also
     counts writes by MCP and unknown tools, and only adds questions);
   - whether `supply.lockfile-edit` should cover MCP tools;
   - two new strict behaviours: an MCP tool whose name has no known
     verb is refused when given a path outside the workspace, and text
     sent through MCP tools (messages, issue bodies) is scanned as
     content.
5. REV-16 made some commands stricter, which its agent accepted:
   - `rsync --delete` or `robocopy /MIR` into any folder outside the
     workspace is now critical;
   - `rsync --remove-source-files` or `robocopy /MOV` is critical when
     either side is outside the workspace;
   - `rimraf dist` asks, as `rm -rf dist` does.
6. Done in 53f0bcb and 45b470f. Two holes found while fixing REV-16
   were there before and are not review items. They were taken as new
   items:
   - `Remove-Item -Path: C:\Users\me -Recurse -Force`, with a space
     after the colon, records no path and raises nothing. PowerShell
     binds the next word to any `-Param:`, but the parser drops it.
     The same flaw leaves `-WhatIf: $false` only suspicious.
   - In PowerShell, `curl.exe -o C:\Users\me\.bashrc URL` resolves to
     the Invoke-WebRequest alias, so the write is only info.
7. R-C1 took the recommended default for `sandbox: preferred`: a
   project's verification command may only use `sandbox: required`.
   `preferred` is held the way `off` is, cannot be approved, and the
   notice says why. Say if a project should be allowed `preferred`.
8. `Remove-Item -WhatIf: $true C:\Users\me`, with a space after the
   colon, is still read as the delete, though PowerShell only previews
   it. 53f0bcb kept REV-16's choice because it fails closed. Making it
   a preview is a one-line change in `whatIf`.
9. S-A2 took the design's rule that a project may only tighten the
   `changes:` keys to mean: a project cannot turn capture off, raise
   `maxFileBytes`, turn `respectGitignore` on, add exclude globs, turn
   `serializeWriters` off or shorten `keepBlobs`. It may lengthen
   `keepBlobs`. Say if any of these should go the other way.
10. P-04 (in `docs/design/probe-results.md`) found that no MSYS2
    program runs at low integrity: Git Bash, and `ls`, `grep` and `cat`
    from Git for Windows, are refused a named object as they start.
    Native programs (Go, Node, npm, Python, `git.exe`) run fine. Claude
    Code's Bash tool on native Windows uses Git Bash, so S-B2 and S-B4
    need another way to run a rewritten Bash call's command inside the
    sandbox. Options:
    - native builds of the shell and tools, such as busybox-w32, which
      is a new download;
    - ritam interpreting the command with `mvdan.cc/sh`, which still
      needs native `ls`, `grep` and so on;
    - the AppContainer backend (S-D1), likely to meet the same rule;
    - no Bash sandbox for Claude agents on native Windows, as today.

    S-B2's low-integrity backend is built (af1db76) and refuses any
    MSYS2 program with "sandbox: bash cannot run at low integrity".
    This decides what S-B4 runs inside it.
11. Where the design was silent, S-A3 and S-A4 chose these. Say if any
    should go the other way:
    - a project may lower `changes.maxDiffLines` but not raise it;
    - a revert that stops at a file someone changed since leaves the
      change set "conflicted", and the steps it did not make stay in
      `.ritam/journal/` for the human;
    - changes found between turns are stored as an external change set
      of the task whose writing turn found them;
    - if recording what an interrupted turn changed fails at start, the
      failure is logged and ritam starts anyway; the next writing turn
      finds those changes as external.
12. S-B2 leaves `sandbox.windows.labelWorkspace` off by default. With
    it off, a sandboxed command on Windows writes only its own folders,
    not the workspace, until lanes (S-C) exist. With it on, the
    workspace is labelled low integrity for the task: any other
    low-integrity process on the machine could write it until the task
    ends, and nothing new can be made at the workspace's top level.
13. R-A1 chose these for a change set's secret check (CC-SECRET):
    - a rule that fires keeps its own severity, and only private keys
      and the honeytoken are raised to critical. The design said
      "harmful otherwise", which would make every JWT (suspicious) or
      build-script edit (info) wait for the human to waive it;
    - a rule is reported on at most 10 lines of one file;
    - content that cannot be read back, or whose hash does not match,
      is a harmful finding (`CC-READ`), not a pass.
14. R-B1 chose these for roles:
    - a reviewer or observer that holds a task's authority may send
      every type, but stays read-only;
    - there is no switch to turn role enforcement off. Setting an
      agent's role to IMPLEMENTER gives it the old behaviour.
15. S-B5 chose these for planted secrets (`sandbox.honeytokens`):
    - they are on by default, and a project may turn them on but not
      off; the global setting is the switch for a false alarm;
    - a planting that fails is left to S-B4, since `Plant` returns the
      error and nothing plants yet.
16. R-A2 chose these for the catalogue of change checks:
    - the review's path rules are reported by the check they are about,
      at its severity: protected files by CC-PROTECTED, lock files by
      CC-DEPS, files that run on their own by CC-SENSITIVE. CC-SECRET
      reports them only when that check is not run;
    - the default `sensitive` and `tests` lists are the longer ones in
      §5.1 and §5.3 (with `.git/**`, `**/test/**/*.cpp` and
      `**/tests/*.rs`), not §10's shorter ones;
    - a project's lists are added to the global ones; dropping a global
      entry or raising a limit is held back and named. A list key with
      no value (`tests:` alone, which YAML reads as null) is refused,
      and `[]` means none;
    - a folder needs at least 2 deletions before the 30% rule counts;
    - to keep false alarms down: a test-skip marker must be a whole
      word in the framework's own spelling, `|| true` counts only in
      scripts, `=======` counts only next to another conflict marker,
      and a mixed-script name means Latin with Cyrillic or Greek.
17. R-C1 chose these for verification commands:
    - a `timeout` of 0 means 10 minutes, an unset `required` means
      true, an empty `when` runs only on request, at most 3 retries,
      and a name of at most 64 characters;
    - a project's command may not reuse a global command's name;
    - no file a command runs is pinned: that code changes every turn
      and runs in the sandbox, so pinning it would hold the command
      again after every change. The approval pins the command line;
    - `ksh`, `ash`, `fish`, `csh` and `tcsh` are refused as shells too.
18. R-A3 chose these for acting on the checks:
    - a change set whose checks could not run stays `captured`, a
      `ChangeCheckFailed` event says why, and it is checked again when
      the task's run next starts. A cancelled run leaves it the same;
    - change sets found between turns are checked like any other, so a
      critical finding pauses the task, and only the authority is told.
      That includes the change set that records the human's own
      `:revert`, so a revert that touches a protected file can pause
      the task;
    - when the author of a change set has left the task, the authority
      is told in its place;
    - there is no new switch: `changes.enabled: false` turns the checks
      off with capture.
19. R-B2 chose these for each task's review policy and roles:
    - the human may ask for less review on one task (`required=0`),
      but `allowSelf` stays global-only everywhere;
    - a project's `reviewers` list and `settle` do not count as
      loosening: the list says who is asked first, not how many
      approvals count, and can only name the approved team; `settle` is
      timing only (0s to 10m);
    - a reviewer named in the settings that the team lacks is refused
      when a task is created, not when the settings load, so a held
      recruit can be approved first;
    - a task may narrow its authority's role: that agent then changes
      no files but still decides;
    - a task role that is unknown, empty or AUTHORITY reads as
      OBSERVER;
    - calls refused because a role was narrowed mid-turn count toward
      the three-refusal rule, which stops the turn and pauses the task;
    - `scope` is stored but has no setting or command yet.
20. R-D1 chose these for following the scripts a call runs
    (`review.scripts`):
    - which shell runs a script's line: on Windows each npm-family
      and make line is read both as cmd and as sh, elsewhere as sh;
      make's `SHELL` and just's `shell` setting pick one when they
      name a known shell and leave the script unresolved otherwise;
      bun's own shell is read as sh;
    - a project may turn following on and raise `depth`, never the
      reverse; `depth` is 1 to 5, 3 by default;
    - a script that cannot be read whole is asked about at levels 0
      to 2 and in manual mode, and only recorded, as info, at level
      3, through a new rule key, `severity_at_level_3`;
    - a review given no access level reads as level 0, files only,
      the strictest.
21. R-C2 chose these for running a verification command:
    - `writes: ["."]` and a folder in `.ritam` are refused when the
      command is run: the run ends as an error and nothing runs;
    - `network: proxy` is refused until the egress proxy exists, so
      a command never runs with the network open;
    - an environment variable whose name looks like a secret is
      dropped, and one the sandbox points at its own folders
      (`TEMP`, `HOME`, the caches) keeps the sandbox's value; the
      run's notes say so;
    - `lane` and `auto` run in the workspace, as there are no lanes
      yet;
    - `preferred` tries a backend that confines writes first, then
      none, and says so; `required` with no such backend is an
      error, never a run without one;
    - a failed run is tried again up to `retries` times (0 to 3),
      not once; an error, a timeout or a cancel is not;
    - `verify.summaryBytes` (6144 by default, 1024 to 65536) caps
      the summary agents are given; a project may only lower it.
22. R-B3 chose these for asking an agent to review a change set:
    - a `REVIEW` closes the request only with a verdict, and one whose
      `change=` names another change set closes nothing, whatever its
      `re=` says;
    - a request is refused for a finished task, a task not started
      yet (its first run would take the request in place of the
      authority's brief), a change set reverted, superseded or
      landed, a reviewer that is not an agent on the task, was
      dropped or is an observer, the author unless `allowSelf`, and
      an agent asked already for that change set;
    - the `REVIEW` goes to the author when it is another agent still
      on the task, else to the authority unless it is the reviewer,
      else to the human;
    - a request lists at most 50 files and 20 findings and counts the
      rest;
    - a request left unanswered is closed with a note recorded to the
      reviewer, which wakes nobody;
    - the human's `REVIEW_REQUEST` is not refused, but opens nothing.
23. M2 chose these for wake and passive deliveries. The first needs
    your answer most:
    - a `PROPOSAL` to everyone that asks nothing is passive, as the
      design's rule 9 says. In the replay's three-agent deliberation
      one agent then never takes a turn: the authority decides before
      the task goes quiet, and that agent's recorded challenge goes
      unused (7 turns become 5). Making such a proposal wake, or
      having the authority mark it as needing a reply, keeps every
      voice in a deliberation;
    - an observer may get a turn from the quiescence rule, so a
      question to it cannot stall the task, but ageing never wakes
      it;
    - the authority counts as the authority whatever role the task
      gives it;
    - a passive message past `communication.maxPassiveAge` wakes its
      agent but stays under FYI;
    - a reply wakes its recipient whenever the ledger counts it as
      closing that recipient's request, whatever its type, since
      agents choose reply types loosely;
    - a `REVIEW` asking for changes or rejecting wakes whoever it is
      addressed to, since the change set's author is not known where
      the mode is decided;
    - every note of the orchestrator's wakes but `retrying`, so a
      kind added later wakes too;
    - a copy to someone it was not addressed to, other than a
      broadcast, is passive.
24. M5e chose these for recap v2, each the choice that shows an agent
    less:
    - a supporting agent sees only the messages it was party to, a
      decision only through a `FINAL_DECISION` it was party to, and
      only the change sets it made or was asked to review; change
      sets made between turns are shown to the authority alone;
    - the authority sees everything, and superseded decisions are
      left out;
    - `communication.recapBytes` is 500 to 100000, and a project may
      set it and `communication.recap`;
    - when the recap must be cut, the conversation goes first, then
      the agent's own messages, the change sets, the decisions, what
      it waits on, and last what it owes; each of the last two drops
      its newest entries first;
    - v2 is the default, as the design's settings say.
25. R-C3 chose these for running verification in a task, all fail
    closed:
    - a `before-decision` command runs on the whole workspace
      whatever its `paths`, and a decision waits for commands that
      are not required too; only a failed required one holds it for
      the human, who approves or rejects it;
    - a project command held for approval stays in force: it runs,
      is refused with the reason, and fails its gate;
    - a sandbox that cannot be set up, or a runner that cannot be
      built, makes every run an error rather than turning
      verification off. So on this machine every `sandbox: required`
      run is an error until S-B6, and a decision that a required
      `before-decision` command applies to is held for the human;
    - a failed run is told to the change set's author (the authority
      for changes no agent made) as an `INFORMATION` note of kind
      `verification-failed`, not a `TEST_RESULT`, which the ledger
      would read as an answer;
    - the flaky caveat is recorded when the decision is taken, even
      when it is then held.
26. M5b chose these for showing an agent the team board as changes:
    - a request that only grew older is not a change, or nearly every
      line would be sent every turn;
    - the quiescence rule's turns carry the changes and count toward
      `communication.boardFullEvery` like any delivery;
    - a malformed reply counts as not seen, so the next board is
      full;
    - `boardFullEvery` must be 1 or more, with no upper bound, and a
      project may set it and `communication.deltaBoard`;
    - the changes table repeats the column names and keeps every
      column a shown row changed in, even one the full board drops;
      the `(unchanged: ...)` summary is shown only when some row
      changed.
27. S-C1 chose these for lanes, each the safer choice:
    - `.git` is never copied into a copy lane: a lane's changes land
      as files, never as history, and a copy would let an agent
      rewrite history in its lane (git worktrees are S-C5's mode);
    - links, pipes and devices are left out of a lane and its
      baseline, since a copied link could lead back into the
      workspace;
    - a folder in `lanes.share` is copied whole and kept out of the
      baseline, because no sandbox verifies `write-confine` until
      S-B4, and linking is not built;
    - a disk whose free space cannot be read refuses the lane;
    - GC keeps the lanes of tasks it does not know;
    - a project may turn lanes on, drop a shared folder and keep
      lanes longer; turning them off, `mode: git-worktree`, a shared
      folder of its own and a shorter `keep` are held back.
28. R-B4 chose these for binding reviews and holding decisions:
    - the gate is on by default (`review.changes.gate: true`), and
      only the global settings can turn it off;
    - until R-B5 (now on `dev`, decision 32), with `reviewers: auto`
      (the default) nobody was asked to review: with the default
      `required: 1`, a
      `FINAL_DECISION` on a task whose agents changed files waits for
      a `REVIEW` that names the change set (`change=CS-n`) or for the
      human's `:approve-change CS-n`; the gate's reason says so;
    - changes made between turns are reviewed like an agent's;
      ritam's own writes are only checked;
    - `:waive` works on critical findings too, but the change set
      stays rejected;
    - the authority's own review counts;
    - a `REVIEW` from an agent that may not review the change, or of a
      change set that was reverted, superseded or landed, is delivered
      as advice with a note, and counts for nothing;
    - a gate that failed hands the decision to the human with a
      `GATES_FAILED` caveat, as R-C3 does for a failed verification.
29. M3, M4 and M5c took the design's defaults, all efficiency
    settings a project may set:
    - M3: `dropAcks: true` and `ackMaxBytes: 160` (1 to 1000). The
      detector is stricter than the design's: a message from the
      human or the orchestrator, one with `change=` or `refs=`, a
      digit, or a word that turns, reports or asks is never an
      acknowledgement ("Ok, done." is delivered), nor is an answer
      that closes any request in the ledger;
    - M4: `batchBoundary: 2s`, `settle: 0` (off) and `maxSettle: 2s`;
      the settle window holds the human's messages too, for at most
      `maxSettle`;
    - M5c: `knowledgeDedup: true` (a switch the design lacked, so off
      is today's behaviour), `knowledgeLimit: 6` and
      `knowledgeBytes: 1500`; a cut entry is marked without a path,
      since whether agents may read `.ritam/artifacts` is still open;
      a cut entry is offered again unless it came first, and an entry
      with room for under 40 bytes of its body is passed over.
30. S-C2 chose these for running agents in lanes, each the safer
    choice:
    - git finds no repository in a lane: each process run there gets
      `GIT_DIR=<lane>/.git` and a ceiling, and the git variables ritam
      inherited are removed, so an agent's git never reaches the
      workspace's `.git`;
    - a turn that cannot get its lane fails rather than run in the
      workspace;
    - lanes need change capture (`lanes.enabled` without
      `changes.enabled` is refused);
    - the workspace's protected paths stay protected beside the
      lane's own;
    - the lanes of a task the store does not know are kept, and
      their folder is logged once.
31. R-D4 chose these for PowerShell's own parser, each the stricter
    choice:
    - `review.powershell.parser` is `builtin` by default; a project
      may turn `pwsh` on, but not off when the global settings have it
      on;
    - a parse error from PowerShell makes the call a parse error, so
      it is asked about (Windows PowerShell's errors for `&&` and `||`
      only add a note);
    - a function that is defined but never called is checked;
    - a command that only PowerShell's parser finds runs in an
      unknown folder if the text changes folder.
32. R-B5 took the design's order and settle, with the stricter reading
    where the design left room:
    - reviewers are asked in this order: the policy's reviewers; agents
      whose role on the task is REVIEWER; the other agents but the
      authority, those of another kind than the author's first; the
      authority last. The author is asked only with `allowSelf`, after
      the authority unless the policy names it;
    - an agent whose kind cannot be told is not taken for another
      kind;
    - an agent whose last turn failed, with nothing readable from it
      since, is skipped until it answers again;
    - an agent with a request open on another live change set of the
      task is asked once it answers;
    - nobody is asked while the checks gate has failed: a harmful
      finding waits for the human's waiver;
    - `review.changes.settle` (20 s) delays asking, and holds an
      author's change sets while a newer one of theirs is still being
      checked; a decision that is held asks at once;
    - with no agent left, the human is asked on the status line
      (`ReviewGateBlocked` with `ask=human`), once per change set and
      hash in a run; there is no new prompt or verb;
    - no new setting: `review.changes.gate` stays the kill switch.
33. S-C3 chose these for landing a lane's change set, each the safer
    choice:
    - nothing calls `Land` yet and there is no human verb: R-E1 adds
      `:land` and R-E2 lands what the gates approve, so until then no
      lane change reaches the workspace;
    - only `approved` change sets land;
    - a conflict is recorded, never resolved: the workspace is left as
      it was and the lane keeps its state; a binary or too-large file
      changed on both sides is always a conflict;
    - the author's baseline takes the lane's version of each file,
      never the merged result;
    - files that `.gitignore` ignores are skipped, not blocking;
    - a journal that does not match its change set is never replayed;
    - protected paths are checked by CC-PROTECTED with the workspace
      as root; with no check set, nothing lands.
34. M7 took these for ranked knowledge:
    - `communication.knowledgeRanking` is on by default, and a
      project may set it either way; off, or when ranking fails, the
      substring search runs as before and the failure is logged;
    - an entry recorded from a message the recipient sent or was sent
      in an earlier turn is still shown when it ranks, so nothing is
      held back (see the gap below on how much that sends);
    - the task's own TASK entry is left out, like the entry recorded
      from a message the turn carries: every prompt states the task;
    - the stop list is plain English, and words that name work on
      code (build, test, run, file, make, fix, error) are kept.

## Live checks the owner runs (paid, `RITAM_LIVE=1`)

The owner runs these by hand; agents never set `RITAM_LIVE=1`. Run them
in Git Bash from the repository root, and send the output back so it can
be recorded.

```bash
# Claude Code: every tool call goes through the hook, and a harmful call
# is refused (haiku model, a few cents). On Windows this also shows
# which shell Claude Code uses (APP-05).
RITAM_LIVE=1 go test -count=1 -v -run TestLive ./internal/agents/claude/

# Codex: the hook config is accepted (no account needed), and a real
# turn goes through the hook (needs a Codex account). This is the Codex
# hook check from APP-04.
RITAM_LIVE=1 go test -count=1 -v -run TestLive ./internal/agents/codex/

# Both CLIs stream activity before a task ends.
RITAM_LIVE=1 go test -count=1 -v -run TestLiveStreamingActivity ./internal/app/
```

Still open:

- AGT-04 step 5: pass Codex's `-c` values as TOML literal strings. It
  needs a live Codex turn and resume to confirm, so it is not built yet.
  Until then a Codex behind an npm shim fails closed.

The design's paid probes are P-01 to P-03 and P-06 to P-14. Their steps
are in the design folder's `00-phase0-probes.md`, and each one says which
work package it unblocks. Write each result into
`docs/design/probe-results.md` using the template there, or send the
output back to be recorded. Run them in a scratch folder, never in the
repository or a real project.

## Known gaps that are not review items

- Bash tilde with a quoted later part (`cat ~/.ssh/"id_rsa"`) is
  resolved under the workspace, and `~user` records an unknown path, so
  a key read only asks or passes.
- `cat /dev/../home/me/.ssh/id_rsa` is treated as a device path. It is
  refused, but not as critical.
- cmd: `start rd/s/q x`, `Start-Process cmd '/c "..."'`, and
  extensionless shims run through `/` (`node_modules/.bin/eslint`).
- In PowerShell and cmd, `*` also matches names that start with a dot,
  but the review does not count it: `Get-Content ~\*` misses
  `.git-credentials`. A recursive read of an ancestor
  (`grep -r . ~`) is info only.
- Found while fixing the decision 6 items:
  - `x[0]= rm -rf ~` hides the rm. bash runs the command after an
    array element assignment, but the parser takes `x[0]=` for the
    program.
  - `Remove-Item -Recurse:$r C:\Users\me` raises nothing. A value only
    known at run time glued to the colon makes the whole word take
    -Path's place; the fix needs the value kept apart from its
    parameter.
  - `Start-Process curl ...` is still read as Invoke-WebRequest, though
    Start-Process never resolves aliases.
  - `Set-Alias -Name: x -Value: y` is not followed, because Set-Alias's
    own parameter reading ignores the colon forms.
- Orchestrator:
  - an agent can look idle before its reply is read (ORC-14 would
    close it);
  - a paused turn's late usage report can lose its message, in about
    2% of runs under stress, which needs its own fix;
  - a reply can be counted twice in one refusal case (ORC-14);
  - `TestAFollowUpIsNotCompletedWhileARetryIsDue` fails in 3 to 9 of
    60 runs with one CPU (`-cpu 1`), on the same scale before and after
    S-A3, and failed once in a full run while other builds ran. Its
    follow-up completes without codex's reply to the retried turn,
    which looks like the first gap above.
- Change capture: a snapshot trusted a file's unchanged size and time,
  so a same-size rewrite within the file system's clock tick (about
  16 ms on NTFS) was missed, and a turn's edit could drop out of its
  change set. Found as `TestRevertWaitsForNoWriter` failing 8 times in
  40; fixed in 5bf2dd0 (a file within 2 s of the earlier snapshot is
  read again), after which it passed 60 of 60.
- A put-back restores the guard's last-seen version, so another
  ritam's write under an agent's change is lost.
- In a git worktree `.git` is a file, so the file guard watches nothing
  useful there.
- TUI:
  - the approval prompt shows only a shell call's command, not Codex's
    `workdir` or Claude's `run_in_background`, `timeout` and
    `dangerouslyDisableSandbox`;
  - lookalike or blank letters are not escaped;
  - the manual key check from TUI-11 step 5 has not been run;
  - the last events of a burst reach the screen up to 100 ms later,
    and each load still reads the task's whole history until TUI-06
    step 2.
- MCP content inside a list (`edits[].newText`) has no path, and the
  verb heuristic has not been checked against real payloads.
- The Unix-only guard tests were only vetted locally, so CI must run
  them. CI's race step has `continue-on-error`; remove it after the
  first green run.
- The sandbox so far (S-B1 to S-B3), for S-B4 to finish:
  - `ritam sandbox exec` prepares a sandbox for every command and never
    releases it, so its private temp and home folders stay behind until
    S-B4 releases them at task end;
  - there is no `sandbox.enabled` kill switch yet. S-B4's step 1 uses
    one, but the design's §14 lists no such key, so S-B4 adds it;
  - `sandbox.network.mode: proxy` is accepted, but the egress proxy
    comes with S-D4;
  - exit code 130 (interrupted) is untested; 137 (a limit) is tested
    with `windows-lowil`'s memory limit;
  - `internal/proc`'s Linux and macOS code changed with S-B1 and was
    only vetted here, so CI must run it;
  - S-B4 must set `Profile.Workspace` and `LabelWorkspace`, prepare
    the sandbox in ritam before it issues tickets or call
    `sandbox.Cleanup(ws, task, isOver)` at task end, and call
    `sandbox.Cleanup(ws, "", isOver)` at start-up once the database is
    held;
  - with `requireVerified` on (the default), `auto` does not choose
    `windows-lowil` until its capabilities are verified on the
    machine, which is S-B6's canary;
  - two label sets for the same path from different tasks are refused,
    so a task whose access level changes mid-run may fail to prepare;
  - `ritam sandbox cleanup` keeps the folders of tasks the database
    does not know. Run from a global launch, the shared workspace
    folder could hold another project's records;
  - Windows refuses a low-integrity process a junction to a folder it
    cannot write.
- The review server finds a hook call's turn by its token with a map
  lookup, which is not constant time. The new sandbox routes compare
  tokens in constant time; the hook path is unchanged.
- Change capture's first scan of a 10,000-file, 200 MB tree took 51 s
  on this machine, against the design's 8 s. About 31 s of that was the
  virus scanner checking each file on first open; with the files read
  once already it took 16 s. A rescan with nothing changed took 0.1 s,
  under the 1.5 s target.
- Change capture (S-A3 and S-A4):
  - `changes.keepBlobs` is checked but nothing removes old contents
    yet, so the blob store only grows;
  - an edit that keeps a file's size and modification time is not
    recorded, because the scan reuses the last hash of such a file. An
    agent that sets the time back could hide an edit from a gate that
    reads change sets, so R-A1 and R-C3 must decide whether to hash
    such files again;
  - its state (`.ritam/changes`, `.ritam/journal`, `.ritam/blobs`) is
    in the workspace, where agents can reach it. Each path is checked
    before use, so a link cannot redirect it, but an agent can still
    delete it;
  - a revert journal that failed is kept for the human, but nothing
    lists or clears such journals yet;
  - the journal is saved every 50 steps (`journalEvery`), and no test
    reverts more than 50 files;
  - a file recorded with no permission bits (000) is restored as 0644;
  - the mock agents never write files, so the offline team does not
    exercise capture; its tests drive it directly;
  - if an adapter stops just after a change set is stored, its
    ChangeCaptured event can be lost; the change set itself is kept.
- Change checks (R-A1 to R-A3):
  - a harmful finding only tells the author and the authority: nothing
    waits for it to be waived until R-B4 adds the decision gate and
    `:waive`. R-B4 must also decide whether `:waive` may waive a
    critical finding, and what a rejected set becomes once all its
    findings are waived;
  - a check still running when the task completes is abandoned, and
    its change set stays `captured`;
  - no secret, planted or not, is looked for in binary files, and a
    planted one is not looked for in files with no kept copy or in file
    names. After a restart a change set that holds an older planted
    value is not caught, since the values live in memory only;
  - a match over several lines is not placed on its own line when
    another line of the same piece matches that rule alone;
  - a zero-width joiner (U+200D) inside an emoji is a harmful
    CC-UNICODE finding;
  - a script without an extension is known only by its `#!` line;
  - a lowered coverage threshold is found only within one hunk.
- Roles, review policy and review requests (R-B1 to R-B3):
  - each adapter now sets a turn's write mode (tools, permission mode,
    sandbox, write rules, change capture) through `core.TurnWrites`,
    since the access grant alone did not stop a writer's CLI from
    editing. S-B4 must keep that path when it rewrites shell calls;
  - a reviewer with `allowWrites` still gets the longer write timeout;
  - a mock authority that sends IMPLEMENT to a mock reviewer gets a
    REVIEW back, has no reply to it, and the task stalls;
  - a QUESTION to an observer is not refused; the observer answers it
    with INFORMATION, which closes the question;
  - `:recruit ... reviewer writes` still stores `AllowWrites`, which
    has no effect for a reviewer (an existing test expects it);
  - an agent that has a sandbox but may not write can still be listed
    as a builder (as before R-B1);
  - a Codex turn whose role is narrowed mid-turn reads through its
    shell, so its reads are refused too; a tool call already running
    when the role narrows finishes;
  - an authority narrowed to reviewer is still briefed as the
    authority, with read-only tools;
  - `review.changes.reviewers` and `settle` are stored and checked, but
    nothing reads them until R-B5;
  - nothing calls `Orchestrator.RequestReview` yet. R-B5 must handle
    its `ErrReviewRefused`, and can ask another reviewer when
    `RequestAbandoned` names the request and the change set;
  - a reviewer cannot read the patch a request names: the review
    refuses agents' reads of `.ritam/`, so the request marks it as
    kept for the human. Letting agents read `.ritam/artifacts` is a
    decision for the owner (M5d needs it too);
  - the header parser drops `change=CS-007` with its leading zeros,
    so requests write the short form, `CS-7`;
  - the change checks' notes still write finding paths raw in
    multi-line text, where a request quotes them;
  - two `RequestReview` calls at once may both send;
  - a request has no verification line until R-C3, and the authority
    gets no passive copy of a `REVIEW` yet; M2's notes below say how
    to send one;
  - for R-B4: `domain.ReviewRequestOf(m)` is the one rule for knowing
    a request, `answersReview` in `ledger.go` decides which `REVIEW`
    answers it, and the request carries `change=` and `hash=`, so a
    verdict can be bound to the hash it was asked about.
- Planted secrets and the sandbox environment (S-B5):
  - nothing calls `sandbox.BuildEnv` or plants the secrets until S-B4
    runs commands in the sandbox. S-B4 must build each command's
    environment with `sandbox.BuildEnv(os.Environ(), p, passthrough,
    realHome)` (the `env.passthrough` key is S-B4's to add), plant with
    `System.honey.Plant(task, p.HomeDir)` after `Prepare` (the pot is
    nil when the setting is off), and on `ErrHoneytoken` from
    `Turn.Issue` only refuse the command, since the task is already
    paused;
  - only an exact copy of a value is caught, so a value split up or
    re-encoded (base64, URL escapes) gets through;
  - with the network on, the npm and AWS tools would send the planted
    files themselves. S-D4's proxy must search each request through
    `ports.SecretScanner` and pause the task; `BuildEnv` drops the
    proxy variables until then;
  - the values live in memory only, so a task gets new ones after a
    restart;
  - the rules `content.honeytoken` and `path.honeytoken-file` stay
    disabled, and an exact search decides instead: the rules are
    compiled once for all tasks and would fire on reads. So CC-SECRET
    finds no planted value, and R-A3 must check added lines through
    the `ports.SecretScanner` seam.
- Verification commands and the runner (R-C1 and R-C2):
  - only `run[0]` is checked for a shell, so a wrapper (`env bash`,
    `busybox sh`, `wsl`, `nice`) is not seen as one;
  - the settings still accept `writes: ["."]`, a folder in `.ritam`
    and `network: proxy`; only the runner refuses them (decision 21);
  - a project's `allowShell: false` stops ritam loading when the global
    settings hold shell commands;
  - old approvals pile up in the approvals file, as hook approvals do;
  - every `sandbox: required` run on this machine ends as an error,
    "no sandbox available for verification", until S-B6 verifies a
    backend, since `sandbox.requireVerified` is on by default;
  - what a run writes in the workspace is captured as ritam's own
    change set, and `build/verify` is not left out of capture; such a
    change set starts no verification;
  - the JUnit link test is skipped where links cannot be made, as on
    this machine, and the Linux and macOS code was only vetted;
  - the workspace a `before-decision` command verifies is keyed by the
    task's change sets, since the orchestrator cannot read the
    workspace, so a change ritam does not capture (another task's,
    the human's) is not seen;
  - after a newer change set cancels a run, the older set's gate stays
    pending, and a set whose findings are waived later is verified
    only at the next run start, and only if it is its author's newest;
  - an agent's writing turn waits for a running command's writer
    lock, for at most the command's timeout;
  - a command that never started (held, no sandbox) is only evented,
    and no agent is told;
  - `before-land` and `:verify` are not built, and the TUI shows the
    new events as any other until R-C4;
  - for R-B4: `Orchestrator.VerificationGate(ctx, cs)` gives a change
    set's gate (ritam's own pass, as no command applies to them),
    `verifyOn` starts what is missing, and `decisionVerification`
    with `deferForVerification` is the decision's seam. Until R-B4,
    "every change set gate has passed" reads as no change set gate
    binding the decision;
  - for R-C4 and R-E1: runs come from `VerificationRuns.ListByTask`
    and `domain.LatestVerification`, the runner has `Cancel(id)`,
    each run a summary ready to show, and a manual `:verify` can
    call `enqueueVerify`.
- Recap v2 (M5e):
  - a decision is matched to its `FINAL_DECISION` message by its
    text;
  - the recap is built when a message is routed, not when it is
    handed over, so it can be a little older than the turn;
  - a combined delivery carries the recap of its first message only;
  - decisions or change sets that cannot be read are only logged, and
    that part of the recap is left out;
  - size, with a session rebuilt at the end of each replay fixture:
    13,037 bytes in v1 and 10,313 in v2 in all (21% less);
    long-session 2,173 against 1,134 and 1,176; a short task costs a
    little more (one-question, sonnet: 555 against 681);
  - for M6: the rollover can reuse `attachRecapV2`, whose recap
    starts with `ports.RecapHeading`;
  - for R-B4: the recap prints whatever state a change set's record
    holds, so `in-review` needs no change to it.
- PowerShell's own parser (R-D4):
  - the helper is `pwsh` when it is on the path, else Windows
    PowerShell 5.1; it starts with `-NoProfile -NonInteractive
    -EncodedCommand` and a fixed embedded script, not the design's
    `-Command -`, with which an unread line on its input would run as
    code; requests are one line of printable-ASCII JSON;
  - on this machine it starts in 1.5 to 1.6 s and takes about 80 MB;
    a text takes 8.6 to 9.2 ms (median) and 20 to 23 ms at worst; the
    200 ms limit is per call, texts over 64 KiB are not sent, and a
    helper that dies before it is ready is tried again after 10 s;
  - `.ps1` scripts are followed only when `pwsh` and
    `review.scripts.follow` are both on;
  - ritam's own parser, found by the corpus and not fixed: a
    `switch` clause `'a' { ... }` is read as a command named `a`;
    `$x > file` and `("a") > file` lose the write; a function's body
    is read only where the function is called;
  - under Constrained Language Mode the helper cannot start: calls
    fall back with a note, but `config check` does not warn;
  - with 5.1 as the helper, PowerShell 7 syntax (`?:`, `??`) is asked
    about;
  - a redirect inside `Invoke-Command -ComputerName { }` is added as a
    local write.
- Agents in lanes (S-C2):
  - a lane is made at an agent's first writing turn on a task, in
    the adapter (`core.PlaceTurn`), so an agent that never writes
    copies nothing; no task has a read-only flag, so the test is the
    agent's role (`core.TurnWrites`);
  - no sandbox confines commands yet, so on Windows a write outside
    the lane is caught only by the review, as harmful rather than
    critical; Codex has no deny rules, so in a lane only the guard
    and the review protect its paths;
  - a planted gitfile or `git init --separate-git-dir` could point
    at the workspace's `.git`; only the review stands in the way;
  - `go build` fails in a lane unless given `-buildvcs=false`;
  - a lane's change set is verified in the workspace, which does not
    hold the change;
  - the review flags reading the workspace from a lane as
    `escape.read-outside`;
  - no event is emitted when a change set is superseded;
  - the scratch folder stays the workspace's `.ritam/tmp`;
  - for S-B4: `ports.TurnScope.Lane` is the write root, and
    `TurnPlace.Protected` / `core.LaneProtected` the deny-write list;
  - for M5d: `ports.LaneProvider.Mirror` copies a task's artifact
    into `<lane>/.ritam/inbox/<task>/`; nothing calls it, and the
    review still flags reads of the lane's `.ritam`;
  - for S-C3: landing or finished lanes refuse writing turns,
    `LaneOptions.Retiring` is told before a lane's folder is deleted,
    lane change sets carry `Root` (the lane), `Lane` (task/agent) and
    `Supersedes`, and `Revert` refuses lane sets;
  - for S-C4 and S-C5: `core.Session.FitsPlace` rebuilds a session
    whenever the folder changes.
- Landing lane changes (S-C3):
  - `ports.ChangeLander` is its own interface beside `ChangeService`,
    so the TUI's fake service did not change;
  - content and permission bits are merged separately;
  - a failure that is not a conflict, such as a disk error, is undone
    and the change set stays approved;
  - a landing's writes are not stored as a change set; the snapshot
    moves forward instead, so a human's edit made meanwhile is still
    caught;
  - blob files are not synced to disk before the journal runs, as for
    a revert;
  - at capture time CC-PROTECTED checks a lane's change set with the
    lane as root, so the guard's absolute workspace paths do not match
    there;
  - after a landing, the author's other open change sets of that lane
    conflict ("baseline changed") until its next set replaces them;
  - a conversation does not show `ChangeLanded`;
  - landing verifies nothing: a lane's change sets are still verified
    in the workspace, so the gate has to decide;
  - for S-C4: other lanes are not refreshed, so a later landing from
    one merges against its own baseline; the hooks are `Conflict.At`,
    `BaseStart`, `MonitorOptions.OnNotLanded`, the orchestrator's
    `ChangeNotLanded` and the `change-conflicted` notice, and the lane
    state `conflicted` is free for the refresh;
  - for R-E1 and R-E2: `:land` calls `Service.LandChange`; R-E2 calls
    it once the gate sets `approved`, and handles
    `ports.ErrLandConflict`, `ErrBusy` and the refusal while a lane
    turn runs.
- Reviewers chosen and asked (R-B5):
  - requests open on a change set that is later superseded, or that
    the human approves, are not closed at once; the chase closes them
    in time;
  - an agent skipped while its turns fail is asked again only at the
    next gate move (a review, a check, the policy, a role, or a closed
    request), not as soon as it recovers;
  - a newer change set that changed only some of an older one's files
    leaves both open, and both are asked for;
  - the replay benchmark does not turn the change-set gates on, so its
    figures are unchanged;
  - `TestTheHumanApprovesAChangeWhileADecisionIsHeld` asserted R-B4's
    interim state (nobody asked); it now has the reviewer asked but
    silent, and still proves the human's approval lets the held
    decision through once;
  - the README's "Not implemented" row still says change-set gates do
    not exist; R-E1 fixes it;
  - for R-E1 and R-E2: `RequestReview` emits `ChangeReviewRequested`
    (change set, hash, reviewer, request) and moves a change set from
    checked to in-review only; nothing sets `approved` yet;
    `Deps.ReviewSettle` takes 0 for the 20 s default and
    `NoReviewSettle` to ask at once.
- Reviews bound to change sets (R-B4):
  - a `FINAL_DECISION` handled before the same turn's usage report
    arrives (the change set comes in with it) is not held for that
    change; R-C3 has the same gap. The tests wait for the capture;
  - an older change set is superseded only when a newer set by the
    same author touched all of its files, since change sets are
    per-turn deltas; a partial overlap stays open and is reviewed
    again;
  - reviews are sent to the author, not the authority, so an
    authority told "work outstanding" while the reviewer is mid-turn
    is never told that turn ended;
  - where a held decision stands lives only in memory, so after a
    restart the authority sends it again;
  - the `approved` state is never set yet (R-B5 sets `in-review`),
    and verification gates only each author's newest change set;
  - `change=` now accepts leading zeros (`CS-07`), still refusing
    `CS-0`;
  - for R-B5: `reviewersToAsk` in `gates.go` is the selection hook,
    `askForReviews` and `startGateWork` run on a deferral and when a
    gate moves, and `reviewerBarred` is the one eligibility rule
    (R-B5 built on these);
  - for R-E1 and R-E2: `decisionGates` skips landed and reverted
    sets; landing can reuse the per-set reports, set `approved` when
    the review gate passes, and call `supersede`/`MarkStale` for
    supersession across lanes.
- Ranked knowledge (M7):
  - the replay with every setting on, before and after (turns are
    unchanged, every fixture still ends COMPLETED):

    | Fixture | Turns | Prompt bytes | Knowledge bytes |
    |---|---|---|---|
    | implement-review-decide | 7 | 31,702 to 32,474 | 0 to 772 |
    | long-session | 61 | 249,531 to 260,445 | 0 to 10,914 |
    | one-question | 3 | 13,718 | 0 |
    | three-agent-deliberation | 5 | 19,564 to 20,140 | 0 to 576 |

    The knowledge was 0 before only because the memory backend's
    substring search never matched; with SQLite it did, now and then;
  - much of the knowledge now sent repeats the recipient's own
    earlier messages, most in long-session; leaving out entries
    recorded from messages the recipient sent or received would cut
    it, and is an owner decision (decision 34);
  - the index is kept in step by triggers on `knowledge`, in the
    statement that writes the entry, not by the repository's Put,
    Update and Delete; any later downgrade fixture must drop
    `knowledge_fts` and its three triggers;
  - `ContextRequest` has no byte budget and no agent: M5c's budget is
    spent once, as before; `Exclude` maps each entry shown to the
    time it had changed, so an updated entry is offered again;
  - the memory backend's scorer does not stem, so the two backends
    agree on the order of clear-cut fixtures, not on scores; tags are
    not indexed;
  - `SQLite.Changes` leaves out the rows FTS5 writes as the index is
    created in a new database, so an untouched database is not backed
    up on exit; an upgrade's backfill still counts;
  - `attachKnowledge` still runs a query at routing that the
    hand-over then replaces, as before;
  - for M5d: `cutKnowledge` is unchanged; M7's changes are in
    `knowledgeFor`, `rankedKnowledge` and `attachKnowledge`.
- Acknowledgements, batches and knowledge (M3, M4, M5c):
  - the replay's fixtures hold no acknowledgement, and its memory
    backend's search matches whole messages, so it finds no
    knowledge: M3 and M5c change none of its figures. On scratch
    fixtures, two acknowledgements cost one turn less (6 to 5), and
    knowledge over five turns fell from 10,055 bytes to 2,609;
  - M4 left turns unchanged and cut prompt bytes per task a little
    (implement-review-decide 32,194 to 31,702), since the recipient
    now sees its sender idle; on a two-question scratch fixture it
    went from 5 turns to 3;
  - M4 does not close the gap behind
    `TestAFollowUpIsNotCompletedWhileARetryIsDue` (an agent shows
    idle before the run loop reads what it sent); it narrows it a
    little. Only senders whose adapter reports usage hold anyone;
  - M5c works out knowledge when a turn is handed over, not when a
    message is routed, so `attachKnowledge` still runs a query that
    is no longer used; an entry recorded from a message the turn
    carries is left out (`messageKnowledgeTitle`); the memory of what
    was shown is not kept across a restart;
  - for M5d: `cutKnowledge(t, e, room)` in `knowledge.go` is where
    the full entry is written and its path added to the mark;
  - for M6: a compaction must call `ib.forgetKnowledge(agent)` and
    `forgetBoard` with `tmu` held;
  - for M7: `knowledgeHits` queries each message's whole text; keep
    the own-message exclusion, or move it to a source field.
- Lanes (S-C1):
  - nothing calls the lane manager yet and `lanes.enabled` is
    `false`; S-C2 builds it and runs its GC;
  - a lane's git commands would find the workspace's `.git` above
    the lane, so S-C2 must stop them, for example with
    `GIT_CEILING_DIRECTORIES`;
  - the scanner matches folder names case-sensitively, so on Windows
    a `.GIT` or `.Ritam` folder is read (a lane still never holds
    one, since lanes filter them themselves);
  - the first lane of a new manager, with no snapshot to reuse, took
    17.6 to 33.6 s for 10,000 files (81.8 MB) against 8.2 to 8.9 s
    for a plain copy, because the blob store writes every blob
    again; with the monitor's snapshot passed in
    (`LaneOptions.Latest`) a lane took 9.2 to 9.6 s, within the
    design's copy time plus 20%;
  - there is no Windows block clone (the drives here are NTFS); the
    seam is `cloneFile`. Linux `FICLONE` and macOS `fclonefileat`
    were only vetted, and folder permissions, which apply only on
    Unix, are untested here;
  - two of 51 mutants live on here, the checks of the folders on the
    way to `.ritam/lanes` and of a task's folder before a delete: no
    link this machine lets a test make reaches them. CI on Linux
    and macOS should kill both;
  - a verification lane named `_verify-<id>` (design 02) fails the
    name check, claims are held in one process only, and nothing
    sets the `finished` state yet;
  - for S-C2 to S-C5: `LaneOptions.Latest` and `ShareCheck`,
    `Baseline(task, agent)`, `CanTransitionLane` (a landing lane
    cannot be removed), the lane is stored as JSON so new fields
    need no migration, and `Create` refuses `git-worktree` for S-C5.
- Team board as changes (M5b):
  - there is no session key, since only the adapter knows whether a
    turn resumes its session: every delivery carries the full board
    too, a new or rebuilt session is always shown it (`RenderBrief`),
    and only a resumed turn (`RenderTurn`) shows the changes;
  - a retry still carries the failed turn's board, which is stale, as
    before;
  - an adapter that reports no prompt mode is counted as having been
    shown the changes;
  - nothing detects a compaction yet; `boardFullEvery` bounds how long
    an agent builds on a board it lost that way;
  - board bytes per turn in the replay, all switches on, before and
    after: implement-review-decide 559 and 431, long-session 416 and
    90, one-question 457 and 393, three-agent-deliberation 455 and
    311 (measured before recap v2 joined the all-on policy);
  - for M6: call `ib.forgetBoard(agent)` (`board.go`, with `tmu`
    held) when a compaction is reported, after `turnUsage` settles
    the turn's board, or the restore overwrites it;
  - for M5a: the awareness paragraph is still written only with the
    full board (`WriteTeamStatus`), and `writeIncoming` takes a
    `resumed` argument.
- Wake and passive deliveries (M2):
  - acknowledgements are passive, not dropped, until M3;
  - a passive delivery still queued when a task completes is cleared
    with the queue;
  - a `PROPOSAL` to everyone that asks nothing is passive (decision
    23);
  - the FYI rule line adds 119 bytes to every turn's prompt until M5a
    moves it into the brief;
  - the notice kinds `rebase-required`, `budget` and `limit` do not
    exist yet; they will wake, as every note but `retrying` does, and
    as R-C3's `gates-passed`, `verification-failed` and
    `decision-deferred` do;
  - replay turns per fixture, before and after: implement-review-
    decide 7 and 7, long-session 61 and 61, one-question 3 and 3,
    three-agent-deliberation 7 and 5. None ends in an idle pause;
  - for M3: the pure acknowledgement check goes just before the last
    `return DeliveryPassive` in `DeliveryModeFor`, and dropping one
    means queueing it as acknowledged in `MessageBus.record`;
  - for M4: the quiescence rule already waits on `ib.outputDue`; the
    batch boundary can reuse it and run `flushPassiveIfQuiet` after
    its settle window;
  - for M5a: the FYI rule line (`writeRuleSection`) moves into the
    brief, and the FYI section stays in each turn;
  - for R-B5: to send the authority a passive copy, add it to the
    message's delivery targets in `MessageBus`, keeping `ToAgent`
    the addressee; `DeliveryModeFor` then makes the copy passive.
- Scripts a call runs (R-D1):
  - the scripts that `install`, `ci`, `version` and `publish` run on
    their own (lifecycle scripts) are not followed, since the design
    names only `run` and its kin;
  - `MAKEFILES` and `MAKEFLAGS` are not read;
  - a recipe whose program is a make variable (`$(CC)`) is asked
    about at every level through `obf.indirect-program`, so make in
    a C project asks;
  - the older `seq.build-file-then-build` still asks when the write
    was in an earlier call;
  - a finding of a rule on `Inputs` does not say which script it
    came through;
  - the reader test's Windows link case is skipped without the
    privilege to make a link; the facts tests cover it;
  - S-B4's grant check must not hold a command from a script (`Via`
    set) to the allowed-command list, but must still check it
    against `DangerousCommands`. The hook payload carries `via`;
  - R-D2 can use `Call.Scripts` (each runner's `Via`, the files it
    read or looked for, and why it is unresolved) and
    `Call.ScriptsUnresolved()`.
- Prompt metrics and short ids (M0 and M1):
  - a turn whose usage report never comes (Codex failing before
    `turn.completed`) keeps waiting for one, so the agent's next
    report, prompt figures included, is billed to it;
  - a turn that ends before the previous turn's usage report is read
    is closed as idle and takes that report. `TestTurnMetricsStored`
    gives its fake turns 30 ms because of it;
  - for agents that report no usage, a message read after its turn was
    closed as idle can leave the reply kind `no_reply` (as before M0);
  - Codex reports no cache writes and no context figures;
  - `change=` is checked for its form only. Change sets exist now, so
    it could also be checked against them;
  - M0's acceptance check against real prompts was not run: P-17 step 1
    needs a machine with real task history, and P-09 has not run. The
    context window is read from `modelUsage[*].contextWindow`, 0 when
    the CLI does not report it.

## Doc follow-ups

- The design README's §5.1 table and `01-sandboxing.md` (around lines
  314, 900 and 920) predate the AGT-04 launcher.
- The design README's §4 table and `01-sandboxing.md` lines 62 to 67
  still describe `taskkill`, which AGT-02 replaced.
- S-B4 must keep `Policy.Grant` before `ask` (APP-07), not after as its
  §11.4 step 2 says.
- STO-10b (P2): route the claude adapter's settings file through
  `fsutil.WriteAtomic`.
- The design README's §5.1 table should list `review/facts`, `brand`
  and `fsutil` among the imports of `internal/changes`. It uses
  `facts.MatchGlob` for `changes.exclude`, as `01-sandboxing.md` §10.2
  says.

## How each item is done, so the work continues the same way

1. Write the review's failing "reproduce first" test and see it fail.
2. Fix it, failing closed. Never weaken a test.
3. Code comments explain why, in full sentences, and carry no plan IDs.
4. Update the docs the item names, and remove its rows from
   `internal/review/rules/testdata/pending-bypass.txt` and
   `pending-normal.txt`.
5. Check:
   - gofmt;
   - `go vet ./...`, and `CGO_ENABLED=0 GOOS=linux go vet ./...` and
     the same for darwin;
   - `go test -count=1 -p 1 ./...`;
   - race on the changed packages;
   - a mutation run in which every mutant is killed or argued
     equivalent.
6. Commit on `dev`:
   - a title of at most 72 characters;
   - a description body whose lines are at most 72 characters;
   - a body that ends with `Review item <ID> (code-review-fixes/<file>).`
     and a `Verify:` line;
   - no co-author trailer.
7. Never run `RITAM_LIVE=1` without the owner's approval. Tests never
   start the real `claude` or `codex` CLIs and never touch the real app
   home.
