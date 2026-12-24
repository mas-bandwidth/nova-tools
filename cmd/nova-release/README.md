# nova-release

nova-release is the one way a release reaches a GitHub repository whose home is
a private git server. The repository lives in a **gate** (a bare repository
reached by ssh, with a Forgejo beside it for review and CI), and GitHub receives
point releases only:

- `publish` pushes GitHub's `main` forward to an annotated tag's commit, and
  the tag, once every check holds, then makes the GitHub release.
- Every ref it writes goes in a **ledger**. `watch` mails when GitHub holds a
  ref the ledger did not write: a gap in the repository's rules, a leaked
  credential or an edit in GitHub's web interface.
- `intake` brings an outside pull request from GitHub into the gate unchanged,
  so the contributor's commits are reviewed privately and land with their own
  SHAs; GitHub marks the pull request merged at the next release.
- `app-create` makes the GitHub App whose key `publish` uses, with one click
  by an organization owner, the key going straight into a secret store.

No other nova tool does this job: nova-fleet sets up machines, nova-secrets
hands a command its credentials, and nova-release is that command for GitHub.

## Install

[Install one tool](../../docs/README.md#install-one-tool), choosing `release`.
It needs `git` on PATH. `nova-release help` prints the manual and changes
nothing; `nova-release help publish` prints one verb.

Exit 0 means done, 1 that a check refused or found something, 2 that it could
not run (a wrong flag, an unreadable ledger, an unreachable gate). Every refusal
is one line on stderr that ends in `run: <command>`.

## publish

```sh
nova-secrets exec --only WIDGET_RELEASE_KEY,FORGEJO_TOKEN -- \
  nova-release publish example-org/widget v1.4.0 \
    --gate git@git.example.com:example-org/widget.git \
    --forgejo https://forge.example.com --forgejo-token-env FORGEJO_TOKEN \
    --app-id 123456 --app-key-env WIDGET_RELEASE_KEY \
    --ledger ~/release/ledger.tsv --intake-ledger ~/release/intake.tsv
```

It refuses, and writes nothing, unless all of these hold:

1. `v1.4.0` is an **annotated** tag on the gate, and its commit is on the
   gate's `main`.
2. **CI.** When the tag's tree has any file under `.forgejo/workflows/` or
   `.github/workflows/`, Forgejo's combined commit status for the commit is
   `success` with at least one status. The Forgejo repository is the gate URL's
   last two path parts. When the tree has no workflow file, it prints
   `CI none: the tree at v1.4.0 defines no workflow (...)` and goes on. No flag
   turns this check off.
3. **Fast-forward.** GitHub's `main` is an ancestor of the commit, or is it.
   An empty GitHub repository is refused: create its `main` first.
4. **Secret scan.** No line added by a commit between GitHub's `main` and the
   commit (each commit's own lines, merges by their combined diff) matches a
   credential pattern: GitHub tokens (`ghp_` and the other prefixes,
   `github_pat_`), AWS key ids, PEM private keys, age secret keys, Slack tokens,
   Anthropic and OpenAI keys, Google API keys and Stripe live keys. A match prints
   `SECRET commit=<sha> file=<path> line=<n> pattern=<name>`, never the text.
   Build test fixtures from parts (`"gh" + "p_" + ...`) so no scanner sees one.
5. **Release notes.** `--notes <file>`, else `docs/releases/v1.4.0.md` in the
   tag's tree, else the section of the tree's `CHANGELOG.md` under
   `## v1.4.0` or `## [v1.4.0]` (also `1.4.0` without the `v`). With
   `--intake-ledger`, every pull request `intake` brought in whose head is in
   the release is credited in the notes by `@login` and `#<pr>`.

Then it appends a pending line to the ledger for each ref it is about to
write, pushes exactly `<commit>:refs/heads/main` and `refs/tags/v1.4.0` to
GitHub in one `git push --atomic`, never forced, reads them back with
`git ls-remote`, appends a confirming line for each, and creates the
GitHub release (name and tag `v1.4.0`, the notes as its body, `--prerelease`
when given). With `--release-by-workflow` the repository's own tag workflow
makes the release, and publish waits for it, asking every 15 seconds for up to
`--wait` (default 15m). Last, it comments the release link on each credited pull
request, once. `--dry-run` runs every check and stops before the first write.

```text
CI success sha=3f2a9c4b7d10 statuses=4
NOTES from=docs/releases/v1.4.0.md credits=1
MAIN old=9b1c...e04 new=3f2a...c41
LEDGER pending=2 file=/home/alice/release/ledger.tsv
PUSHED 3f2a...c41:refs/heads/main refs/tags/v1.4.0:refs/tags/v1.4.0
LEDGER confirmed=2 file=/home/alice/release/ledger.tsv
RELEASE created url=https://github.com/example-org/widget/releases/tag/v1.4.0
COMMENTED pr=#12
PUBLISH OK repo=example-org/widget tag=v1.4.0 sha=3f2a...c41 release=https://github.com/example-org/widget/releases/tag/v1.4.0
```

`MAIN old=... new=...` is GitHub's `main` before and after: the fast-forward.

**A run that stopped part way** (the push landed, the release did not) is
finished by running the same command again. It sees GitHub holding `main` and
the tag already, prints `PUSHED none: GitHub holds main at <sha> and v1.4.0 already`,
writes any ledger line that is missing, and makes the release and the
comments that are missing. It never pushes twice and never moves a tag GitHub
holds.

**The credential.** Give a GitHub App: `--app-id` and `--app-key-env`, the
variable holding the app's private key (PEM). publish signs a short token with
the key, finds the app's installation on the repository, and asks for a token
for that one repository: `contents` read for the checks, then `contents` write
for the push, plus `workflows` write when the release changes a file under
`.github/workflows/` (GitHub refuses that push without it) and `issues` write
when there are pull requests to comment on. Or give `--token-env`, a variable
holding a token. Either way the token reaches git only through a credential
helper that reads it from the git process's environment: it is never on a
command line, in a file or in a URL, and git's own configured helpers are not
asked. The gate is reached with your own git and ssh configuration.

`--github <base>` names another GitHub (an Enterprise server's
`https://ghe.example.com`, whose API is under `/api/v3`).

## baseline

```sh
nova-release baseline example-org/widget --ledger ~/release/ledger.tsv
```

Records each of GitHub's branches and tags as known, one ledger line each
(source `baseline`), and prints `BASELINE OK repo=example-org/widget refs=<n> wrote=<n> file=<file>`.
Run it once, when the repository's home moves to the gate; a second run writes
only what changed.

## watch

```sh
nova-secrets exec --only SMTP_PASSWORD -- \
  nova-release watch --ledger ~/release/ledger.tsv --state ~/release/watch.state \
    --switched example-org/widget --mirrored example-org/gadget=git@git.example.com:example-org/gadget.git \
    --smtp mail.example.com:587 --smtp-user watch@example.com --smtp-password-env SMTP_PASSWORD \
    --from watch@example.com --to alice@example.com --to bob@example.com
```

- A **switched** repository (GitHub gets releases only) drifts when GitHub
  holds a branch or tag whose sha is not the ledger's newest line for that ref,
  or that the ledger never wrote, or lacks a ref the ledger wrote. Pull request
  refs are not read. It prints
  `DRIFT repo=<repo> ref=<ref> github=<sha|-> ledger=<sha|->`.
- A **mirrored** repository (not switched yet; a separate pull keeps the gate in
  step with GitHub) is stuck when one of GitHub's branches or tags differs from
  the gate's at the same GitHub sha in two runs in a row. A ref only the gate
  holds is ignored. It prints `STUCK repo=<repo> ref=<ref> github=<sha> gate=<sha|->`.

Each finding is mailed once, one message to each `--to` (a relay can deliver a
message with several recipients twice), over SMTP with STARTTLS required: a
server that does not offer it is refused before a credential is sent. The
password is read only from the variable `--smtp-password-env` names. The state
file remembers what was mailed to whom; a finding that clears and comes back is
mailed again, and a message that failed is sent on the next run. Without `--to`
the findings are only printed.

The last line is `WATCH OK repos=<n> findings=0 mailed=0`, or `WATCH FOUND ...`
and exit 1. A repository it could not read is named on stderr, exit 2, after the
others are watched. It never writes to GitHub. Run it on a timer, every 15
minutes for example.

## intake

```sh
nova-secrets exec --only FORGEJO_TOKEN -- \
  nova-release intake example-org/widget 12 \
    --gate git@git.example.com:example-org/widget.git \
    --forgejo https://forge.example.com --forgejo-token-env FORGEJO_TOKEN \
    --intake-ledger ~/release/intake.tsv
```

It reads pull request 12 from GitHub's API (`--token-env` for a token, else
anonymously), fetches `refs/pull/12/head`, checks it is the head the API
named, and pushes that commit unchanged to the gate as
`refs/heads/intake/gh-12`. A branch there at another sha is refused; it never
forces. It records the repository, number, author login, head sha and time in
the intake ledger, then opens a Forgejo pull request from `intake/gh-12` into
`main` whose title and body link the GitHub one and say it lands by a **merge
commit only**: a rebase or a squash would give the commits new SHAs, and GitHub
would not mark the pull request merged when the release reaches it.

Forgejo learns of the branch when its sync carries the gate's push, which can
take minutes: intake asks again every 15 seconds for up to `--wait` (default
10m), prints `WAITING for Forgejo to see intake/gh-12, ...` once, and its last
line `INTAKE OK repo=... pr=12 login=... sha=... branch=intake/gh-12 forgejo=<url> waited=<time>`
says how long it waited. Running it again changes nothing that is done.

## app-create

```sh
nova-release app-create --org example-org --name example-org-release --listen 127.0.0.1:8765 | nova-secrets set EXAMPLE_ORG_RELEASE_KEY
```

The GitHub App manifest flow. It prints
`OPEN http://127.0.0.1:8765/ in a browser signed in as an owner of example-org, ...`
on stderr; that page sends the app's manifest (private, no webhook, redirect
back to this listener) to the organization's new-app form, where the owner
confirms once. GitHub sends the browser back with a code, which the tool
checks against the run's random `state` and exchanges for the app. It prints
`APP id=<id> slug=<slug> install=https://github.com/apps/<slug>/installations/new`
on stderr and writes the private key to stdout, which must not be a terminal:
the key goes into the pipe and is never shown. The client secret and webhook
secret in GitHub's answer are not kept. Then install the app on the
repositories it releases, from the `install=` link.

Permissions are `contents` write, `metadata` read, `issues` write and
`workflows` write; with `--admin`, `administration` write and `metadata` read
(an app that sets rulesets). `--permission <name>=<read|write|none>`, repeated,
adds or changes one. `--listen` is a loopback address; `--wait` (default 30m)
bounds the wait for the owner.

## Ledgers

The ledger is a tab-separated file of the refs written to GitHub, in the order
written:

```text
2026-12-01T18:04:10Z	example-org/widget	refs/heads/main	3f2a...c41	publish v1.4.0 pending
2026-12-01T18:04:11Z	example-org/widget	refs/heads/main	3f2a...c41	publish v1.4.0
```

time (UTC), repository, ref, sha (for a tag, the tag object), and the source:
`baseline`, `publish <tag> pending` (written before the push) or
`publish <tag>` (written once GitHub holds it). So a run that stops between its
push and its confirmation leaves no ref on GitHub that the ledger does not
account for: watch counts a ref's newest confirmed sha and every pending sha
after it as known, and the next run of the same publish confirms what landed
without pushing it again. `cmd/nova-release/tla/` holds the model of this, and of
watch's mail, with the checks that bind the code to it. The intake ledger is the same shape: time,
repository, pull request number, author login, head sha. Both are only ever
appended. A line that does not parse is refused, with the line's number, never
skipped: a ledger the watch cannot read is a guard that cannot see. Keep both
in a directory only the releasing login writes.

## Refusals

| Refusal | Exit | What to do |
|---|---|---|
| `nova-release publish: missing <owner>/<repo>, <tag>, --gate, --ledger, a GitHub writer (--token-env, or --app-id with --app-key-env); run: nova-release publish -h` | 2 | Every missing input is named at once. |
| `nova-release publish: <tag> on the gate is a lightweight tag (it names commit <sha>); a release tag is annotated; run: ...` | 1 | Make the tag with `git tag --annotate`. |
| `nova-release publish: GitHub's main (<sha>) is not an ancestor of <tag> (<sha>): publish only fast-forwards and never forces; run: ...` | 1 | GitHub holds a commit the gate's main does not: read the remedy's log, and bring that commit into the gate by review. |
| `nova-release publish: Forgejo's combined status for <sha> is "<state>" with <n> statuses; a release needs success with at least one; run: ...` | 1 | Wait for CI, or fix it, and tag again. |
| `nova-release publish: the secret scan matched <n> added lines in <base>..<sha> (listed above, without their text); nothing was pushed; run: git show <commit> -- <file>` | 1 | Take the secret out of the gate's history, revoke it, and tag again. |
| `nova-release publish: no release notes for <tag>: ...; run: nova-release help publish` | 1 | Add `docs/releases/<tag>.md` or a `CHANGELOG.md` section, or give `--notes`. |
| `nova-release publish: the notes (<file>) do not credit <credits>, brought in by intake and in this release; name each @login and #<pr>; run: ...` | 1 | Credit each one in the notes. |
| `nova-release publish: <file> line <n> is malformed (<why>); a ledger is appended by nova-release only; run: sed -n '<n>p' <file>` | 2 | Restore the ledger from its backup; never hand-edit it. |
| `nova-release watch: <n> findings (listed on stdout); run: nova-release help watch` | 1 | Read each DRIFT or STUCK line. |
| `nova-release intake: the gate holds intake/gh-<pr> at <sha>, not the pull request's head <sha>; intake never forces; run: ...` | 1 | The pull request moved after an earlier intake: review the new head under another branch by hand, or delete the old branch on the gate first. |
| `nova-release app-create: stdout is a terminal, and the app's private key is written to stdout; pipe it into a secret store; run: ...` | 2 | Pipe it, as the remedy shows. |
