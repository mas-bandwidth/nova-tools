# nova-tools roadmap

Ideas and future work for nova-tools. Nothing here is scheduled; the owner decides when scope widens. Entries are data; the tables are rendered by nova-roadmap.

<!-- nova-work:future:start -->

| feature | done |
|---|:---:|
| nova-reserve slots bound CPU, so N one-slot jobs cannot saturate a bench | ❌ |
| Known gap (PR #6659 review): runner-packages installs the MemorySanitizer libc++ with cmake --install as root from a build directory the fleet login owns; build and install it in a root-owned directory, so a login without sudo cannot reach root through the next run | ❌ |
| Known gap (PR #6659 review): openssh.yml builds sshd as the fleet login and installs and runs it as root; build it in a root-owned directory (or as a build login of its own), so a login without sudo cannot reach root through the next run | ❌ |
| Known gap (PR #6659 review): audit every place a root-run file or unit templates nova_home (the login's HOME from its facts); take the home from the passwd database, as the health play's disk report now does | ❌ |
| Place one heavy job on the quietest bench fleet-wide | ❌ |
| race-detector-tiers — PR #6301, branch quality/race: unit and functional tiers under -race | ❌ |
| bus-latency-benchmarks — PR #6302, branch perf/bus-benchmarks: functional benchmarks for nova-bus send-to-hook latency and hook idle cost | ❌ |
| nova-fleet up applies the netwatch play as part of fleet setup | ❌ |
| Remove the dead nova_seal_store guards in roles/secrets-refresh (dead since #6279) | ❌ |
| nova-sandbox refuses a --write grant covering its own binary or anything on PATH that chooses it | ❌ |
| nova-sandbox probe prints bin= like check and show | ❌ |
| A VM mock fleet so nova-fleet up can be run cold end to end | ❌ |
| Verified commits: one GitHub account per friend and one for the fleet, each backed by a real email, so every commit shows Verified as the identity that made it | ❌ |
| MicroVM sandboxing: nova-sandbox runs unattended work in a microVM with an egress allowlist, so a card branch carrying a malicious test cannot reach the host, its keys or the tailnet | ❌ |
| Bug: the github-runner role's online check gives up after 60 s, but GitHub takes 2-4 min to release a restarted runner's session, so a good apply reports runners offline | ❌ |
| Idea, the owner's decision: the tailnet admins' Tailscale SSH into tag:nova and tag:runner as root takes a check instead of accept; the policy merge only adds rules, so it also needs the merge to replace the old accept rule | ❌ |
| nova-cairn open: two first opens of one session at the same time settle on one open record; CairnStore.tla's Open becomes a header step and a log step first, then the code follows | ❌ |
| nova-reserve: several runs in one terminal process group (make -j, a script, a PTY harness) share the terminal and job-control stops; JobControl.tla is extended to more than one run first | ❌ |
| nova-sandbox on macOS: a --read or --write reached through a chain of symlinks or a symlinked ancestor is granted as a one-hop link is | ❌ |
| Idea, the owner's decision: nova-bus hook --service carries the caller's PATH into the unit for --exec, as it does for --codex-thread | ❌ |
| nova-config machine records carry a per-machine firewall allow-in list that the tailscale role reads, so a machine's extra ufw rule (space2/space3: in on eno2 proto udp from 10.77.0.0/24) no longer depends on passing -e nova_firewall_allow_in on each up or tailscale run | ❌ |
| nova-fleet windows-runners retires an admin runner whose entry left windows_admin_runners: its GitHub registration (removal token), service, directory and marked local account | ❌ |
| nova-bus hook --service writes a nova-config service record (seat, keys NOVA_BUS_PASSWORD, env) instead of a launchd or systemd unit holding the bus password in plain text; the services play then owns the unit | ❌ |
| nova-bus hook backs off while its wake target is absent (no Monitor on the wake file, no harness server) instead of exiting 1 and being restarted every 10 s by its supervisor (16,953 restarts in one log, 2026-11-12) | ❌ |
| nova-reserve follow: a long-running server holds its machine's exclusive reservation only while its loopback health probe reports load (plus an idle grace), so others read the machine as free in one status call whenever the server is idle; Follow.tla is checked, the trace check binding follower.tick to it is owed, and the push form (the server taking and letting go of the hold itself, with no probe) replaces the poll once a server does it | ❌ |
| nova-reserve hands freed slots to waiters in arrival order, so a long waiter is not passed by later ones (captain 2026-11-12: a waiter since 17:13Z was passed by three later arrivals) | ❌ |
| nova-fleet tailscale: the Tailscale SSH switch's revert survives a reboot or a killed job inside its window (a boot-time check of a pending switch), so a power loss there cannot leave Tailscale SSH off without a proven key login | ❌ |
| nova-fleet: the Tailscale SSH switch's functional test writes its runs as traces that a SSHOffTrace.tla checks are behaviours of SSHOff.tla, binding the model to the code | ❌ |
| Approved by the owner 2026-11-13, in progress: rented machines as first-class fleet members, built in order: (1) the machine record gains provider, provider id, hourly price, purpose, rented-by and a return-by time, and one command lists rented boxes with their cost and overdue state; (2) nova-fleet rent and return verbs for Latitude and AWS: rent creates the box, checks its hardware against the ask (NIC model, cores) and deletes it on a mismatch, joins it and writes the record; return removes its runners, tailnet entry, record and the box; AWS temporary boxes stay off the tailnet with no seat or secrets; (3) an idle report of rented boxes with no load for N minutes (2026-11-13: four Latitude boxes rented with the wrong NIC, rented boxes billing idle after their drivers died, teardown programs living in a session scratch folder) | ❌ |
| Gap, needs the owner's go-ahead: a red scheduled (nightly) run notifies nobody and nothing shows the fleet's red scheduled runs in one place, so moo's nightly failed every day 2026-11-10 to 2026-11-21 at one commit (d6a57e8c) unseen until an unrelated PR hit the same error | ❌ |
| Unfinished, needs the owner's go-ahead: find the cause of every scheduled workflow that was red on 2026-11-21 | ❌ |
| Gap, needs the owner's go-ahead: nothing pins or records the image and compiler of GitHub-hosted jobs, so an ubuntu-latest move (24.04 to 26.04, GCC 15 rejecting a buffer under -Werror, moo#76) shows only as a red job; options, not chosen: pin the image version in workflows, or record the toolchain version per run and alert on a change | ❌ |
| Gap, needs the owner's go-ahead: no check finds per-commit jobs whose cold build exceeds the runner hook's 120 s limit, which overrides a job's timeout-minutes, so each fails only when GitHub evicts its cache (serialize.moo 2026-11-21, cache unused 7 days, worked around by a daily run in serialize.moo#35) | ❌ |
| Measurement for ci-cold-build-limit: under fleet load with bench work on the CI hosts, schema's lang-clean (elixir) was cancelled by the 120 s limit in 5 of 11 per-commit runs on 2026-11-21 (one after its last test printed OK); its green runs took 78-109 s | ❌ |
| Question for the owner: a runner service's environment exports MOO and MOO_ANALYZE (~/sdk/moo-v1.3.0), which a repository's Makefile takes with ?= over the moo its job just built, so serialize.moo's ARM64 job tested the runner's moo on 2026-11-21; should runner-wide variables exist for tools repositories build themselves | ❌ |
| nova-roadmap meets the command-line contract: one-line refusals ending in run: nova-roadmap <verb> -h, no Go flag-package text, an entry in toolSpecs and a faults_roadmap_test.go; this changes its stderr, never a rendered page | ❌ |
| Bug: the github-runner role retires a runner by waiting for it to be idle, then stopping its unit, then removing it from GitHub; a job the runner takes between the idle check and the stop is killed, and the removal then fails "currently running a job". The unit should stop taking jobs before the idle wait (stop the listener, or remove the registration first and wait for the running job). Seen 2026-11-13 under a full rocketnet queue: bench-nyc-4-10 on a count drop, the org runners amd-2-2, amd-3-2, amd-2-1 and amd-3-1 on an org-scope retire (three runs, each failing the same way), hulk-7 on a repo-scope retire, and a big endian s390x job on amd-2-1 cancelled after 7 s | ❌ |
| Bug: nova-fleet up fails join on a stock Ubuntu 26.04 EC2 image, which enables the amd64v3 architecture variant (/etc/apt/apt.conf.d/90arch-variant, 99enable-amd64v3) and ships every package as an amd64v3 build; runner-packages resolves the plain amd64 builds of the same versions and apt refuses them as downgrades. join should bring such a machine to the fleet's plain amd64 before runner-packages (drop the variant, reinstall the v3 packages as baseline) and say so in a receipt (2026-11-14: ten c7a.8xlarge on ami-0547ecbf0e9b4aeb5, 480 packages each, converted by hand before up) | ❌ |
| Bug: the SDK-TOOLCHAIN audit checks the shared SDK's pinned toolchains, not what a runner login's job resolves. A job's dtolnay/rust-toolchain installs stable with the minimal profile into the login's own RUSTUP_HOME and makes it the default, so cargo clippy and cargo fmt fail on every later job while the audit says 34/34. The audit should run as each runner login with its unit's environment (PATH, RUSTUP_HOME, CARGO_HOME) and check that the default toolchain resolves cargo, cargo clippy and cargo fmt, and that the runner's commands (gh among them) are on that PATH (2026-11-14: aws-schema-6-4 failed with 'cargo-clippy' is not installed; aws-schema-5-4 had no gh) | ❌ |
| Gap: nova-config refuses an aws rented record that shares its name with a machine record ("an aws box, which no play may reach, cannot share its name with machine ..."), so a rented host the plays do reach (joined with nova-fleet up, a machine record, runners) has nowhere to record its provider id, market, spot request and $/h, and nova-fleet rented does not list it or its cost. A rented host should be able to carry both: the machine record for the plays and the rented record for the bill (2026-11-14: aws-schema-1..8 and aws-schema-bench-1..4, price kept on EC2 tags instead) | ❌ |
| The fleet's automatic-reboot window (hand-set 2026-11-05 in /etc/apt/apt.conf.d/52nova-reboot-window, one host per 15 minutes, not yet in any play) fires only when the host is idle: no nova-reserve holder and no runner job running, else it defers; when it lands as a play, remove the temporary hold files /etc/apt/apt.conf.d/53nova-no-auto-reboot-hold put on 2026-11-13 on amd-1, amd-2, amd-3, hulk, hetzner1, hetzner2, intel and space (hulk rebooted itself mid-work at 09:00 UTC) | ❌ |
| Owed, the owner 2026-11-22 ("i can be bankrupted by leaving a machine running too long"): a rented machine past its return_by is returned automatically (runners, IP, record, box) or raises an alarm nobody has to look for; aws-win-ci-20261116 ran five days past its return_by, USD 238 wasted, seen only by reading nova-fleet rented | ❌ |
| nova-fleet github-runners: a host whose github_runner_casefold_dir is turned off ('' in host_vars) has its case-folding scratch taken down: the fstab line removed, the loop mount unmounted once no job holds it, and the image deleted; today turning it off leaves all three in place | ❌ |
| nova-fleet: a cleanup rule for the case-folding scratch (/srv/casefold/scratch): directories a job left behind (a killed test skips its own cleanup) are removed by age, as the health play's disk clean does for a runner's TMPDIR, so the 1G image cannot fill | ❌ |
| nova-fleet tailscale: every Linux machine's hostname, /etc/hosts and cloud-init match its record name, and every machine gets the fleet's shell prompt (closed PR #6365, branch feature/hostnames) | ❌ |
| nova-fleet github-runners: an opt-in probe finds runner workspace clones (shallow, promisor tree:0) that make git abort in actions/checkout's fetch (closed draft PR #6421, branch fleet/runner-workspace-git-probe) | ❌ |
| Known gap (C1, PR #6700): a macOS runner login's wall is pf, so it covers TCP and UDP only; Unix-domain sockets of other logins that any login may connect to (a Homebrew Postgres's /tmp/.s.PGSQL.<port>, a shared /tmp or /private/var/run socket) are reachable by its jobs. The proof should list every socket file another login owns that the runner login may connect to (connect(2) as the login), and each be closed (0700 directory or 0600 socket) or proven to authenticate | ❌ |
| Known residual (C1, PR #6700): the runner login is kept from posing as another login's TCP server only for ports that login has listened on since boot; a UDP port, or a TCP port first used after the login bound it, is not covered, and a connection the login opened before the guard's next run (60 s) is kept by pf's state until it closes | ❌ |
| nova-fleet github-runner: each Linux runner unit gets a MemoryMax bound, so a runaway job is killed inside its own runner (closed draft PR #6407, branch fleet/runner-memory-max) | ❌ |
| nova-tools CI: the functional tier runs the same tests on every runner; nova-fleet's play tests that skip without ansible-playbook move to the fleet job (tag fleetplay), where a missing tool fails them | ❌ |
| github-runners play on intel: its runner units predate the play making the tool caches, so ~/.cache/staticcheck is missing and read-only and nova-tools lint fails on intel-1/intel-2 (2026-12-04); run after intel's planted-violations nightly and the rocketnet session's plays there | ❌ |
| sdk-toolchain on intel with nova_sdk_aside_dir=/home/nova/sdk-aside-2026-12-04, to move go1.26.10 aside (go1.26.11 is already linked); held 2026-12-04 while intel's planted-violations nightly used go1.26.10 | ❌ |
| space has a second SDK at /home/nova/sdk (go1.26.6, dotnet-10.0.401 and other unpinned entries) beside /opt/nova/sdk; sdk-toolchain stops there with SDK-IN-USE because the fleet login's ansible python and dotnet builds run from it (2026-12-04); decide whether it goes, then move it aside when idle | ❌ |
| Bench housekeeping timers (nexus #929): live on hetzner1, hetzner2 and amd-2 on 2026-12-04; amd-3 has nexus-server built in ~/nexus and needs its dry run, services row and play; amd-1 after the MiniMax trial; intel and hulk when the other sessions free them | ❌ |
| Write deploy keys for mas-bandwidth/nova-tools on the benches, so children push from a bench: one key per bench, private half in nova-secrets, installed by github-runners --tags deploy-keys; adding a key to the repo needs the keys API through the Studio gh login, which needs the coordinator's per-repo allowance (as prax, 2026-12-03) | ❌ |
| amd-1's runner_env stays MAKEFLAGS=-j2, CARGO_BUILD_JOBS=2, GOFLAGS=-p=2 (load 45 during the MiniMax trial, 2026-12-04); raise to 4 as amd-2 and amd-3 were (records rev 2830/2831, github-runners run) once the trial ends | ❌ |
| intel overloaded (load ~68 on 16 cores: rocketnet runners, a QEMU VM, nexus jobs near the 2-minute cap, 2026-12-04): fewer runners on intel or move the QEMU VM, through the record, after the rocketnet session is done there; report before and after load | ❌ |
| Restage nexus's packaged drivers/fleet once nexus #939 merges: tools/fleet/check_pin.py --stage finds 92 differences between the installed drivers/fleet (11-27 pin 07c6fed) and the pinned nova-tools commit; the deploy script carries drivers/fleet forward, so it is never restaged by a deploy | ❌ |
| nexus #939 (fleet plays follow nova-tools main, pin check) and #949 (cache-warm names hetzner2's runners, android per runner) are open and red only from the aws-nexus-ci runners that lack the fleet's packages (2026-12-04); re-run their failed jobs and merge on green once those runners are fixed | ❌ |
| captain's wsl-watchdog reaches its rung-2 Windows reboot every day 2026-12-01 to 12-04 (Windows tailscale self=False, the rung-1 restart does not recover it), taking captain's Windows runners offline; the root cause is not found | ❌ |
| amd-1 root at 84% (~/johnny-reimplc-batch 121 GB, /home/ghrunner 165 GB) and /tmp tmpfs work dirs (/tmp/core-l1-rowan 5.7 GB) driving swap, 2026-12-04; left as the owners' work: their owners clear them, or the health clean ages them out | ❌ |
| github-runners on hulk stops at its lockdown guard: RUNNER-LOGIN-WRITABLE hulk ghrunner: /var/snap/cups/1277/tmp /var/snap/cups/common/run/cups.sock (2026-12-10); decide whether the cups snap goes or joins the snaps the runner login must not reach (hwctl), then run github-runners on hulk, whose units still lack ~/go/pkg/sumdb | ❌ |
| github-runners on space fails at "the runner login's ~/sdk names it": ansible runs it as the runner login with the discovered interpreter /home/nova/sdk/bin/python3.15, which that login cannot execute (Permission denied, rc 126; 2026-12-10); bound up with fleet-space-home-sdk; then run github-runners on space, whose unit still lacks ~/go/pkg/sumdb | ❌ |
| Owed: the CI-rules watchdog never armed on mini-m5; fix its nohup detach, and arm it only after the nexus jobs that run 120-123 s are trimmed | ❌ |
| complete | 0% |

[Source data](roadmap.sexp)

<!-- nova-work:future:end -->

## End state: nova-tools moves into Nexus

Each nova-tools piece becomes a verb of the one [Nexus](https://github.com/robotgamedevelopers/nexus) application, tracked in Nexus's [meta-harness track](https://github.com/robotgamedevelopers/nexus/blob/main/docs/ROADMAP.md#meta-harness). Once parity is proven there and the public Nova seed docs point onward, nova-tools is frozen and archived.

<!-- nova-work:inside-nexus:start -->

| feature | done |
|---|:---:|
| 1. cairn, roadmap, reserve, config and secrets: already Nexus builds (nexus-cairn, nexus-roadmap, nexus-reserve, nexus-config, nexus-secrets); each becomes `nexus <verb>` in the one binary ([nexus Meta-harness 10](https://github.com/robotgamedevelopers/nexus/blob/main/docs/ROADMAP.md#meta-harness)) | ❌ |
| 2. fleet and sandbox become `nexus fleet` and `nexus sandbox` ([nexus Meta-harness 10](https://github.com/robotgamedevelopers/nexus/blob/main/docs/ROADMAP.md#meta-harness)) | ❌ |
| 3. nova-bus replaced by Nexus's bus and inbox for AIs living in Nexus ([nexus Meta-harness 3](https://github.com/robotgamedevelopers/nexus/blob/main/docs/ROADMAP.md#meta-harness)) | ❌ |
| 4. The public Nova seed docs that reference nova-tools get an honest pointer to the Nexus replacement, before archiving | ❌ |
| 5. Once parity is proven inside Nexus, nova-tools is frozen and archived: no further maintenance, a README pointing to Nexus, the repository read-only ([nexus Meta-harness 12](https://github.com/robotgamedevelopers/nexus/blob/main/docs/ROADMAP.md#meta-harness)) | ❌ |
| complete | 0% |

[Source data](roadmap.sexp)

<!-- nova-work:inside-nexus:end -->
