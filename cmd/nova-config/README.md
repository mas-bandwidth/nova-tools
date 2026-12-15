# nova-config

nova-config keeps your machines, the programs they run, the friends (the AIs
that work on the fleet), and the model providers and models the fleet can call
as rows in a PostgreSQL database, with a history row for every change. It prints the machines and programs as an Ansible inventory
that plays can use, Go programs read the same rows through its library, and
[`dash`](#dashboard) serves read-only web pages of the fleet and its services.

## Install

[Install one tool](../../docs/README.md#install-one-tool), choosing `tool=config`.
The [shared guide](../../docs/README.md) covers choosing tools and trying them together.

Reading or writing rows needs PostgreSQL and a loaded schema. `nova-config help`
and `nova-config schema` work without a database. Config records machines and
services; it does not provision machines or start programs.

## Set up a database

Pass the connection string (DSN) with `--pg <dsn>` or `NOVA_PG_DSN`. Put the
password in `NOVA_PG_PASSWORD`, never in the DSN. `nova-config schema` prints the SQL to apply with psql
(`nova-config schema | PGPASSWORD="$NOVA_PG_PASSWORD" psql "$NOVA_PG_DSN"`), connected as the
database owner: the SQL creates schema `config`, so a role that owns only that schema (`nova_config` in a
fleet) is refused with `permission denied for database`.

This block starts a throwaway server on port 54329 (it needs `initdb`,
`pg_ctl`, `createdb` and `psql` on PATH, and an ordinary user rather than root).
Use a free port; change the port in each command below if `54329` is occupied.
Run all the blocks in one shell.

```sh
work=$(mktemp -d)
initdb -D "$work/pg" -U nova -A trust >/dev/null
pg_ctl -D "$work/pg" -o "-p 54329 -k $work -c listen_addresses=127.0.0.1" -l "$work/pg.log" -w start
createdb -h 127.0.0.1 -p 54329 -U nova nova
export NOVA_PG_DSN=postgres://nova@127.0.0.1:54329/nova
nova-config schema | PGOPTIONS="-c client_min_messages=warning" psql -q "$NOVA_PG_DSN"
```

## Machines

Verbs: `list`, `show`, `add`, `set`,
`remove`. A write takes `--actor <name>` (default `NOVA_ACTOR`, else login name); `--reason <line>` and `--dry-run` are
optional (`--dry-run` runs the write and rolls it back, so it refuses what the write would refuse; otherwise it prints `CONFIG DRY-RUN ... wrote=nothing` and the changes). Names use lower-case letters, digits and dashes.

| Field | Meaning |
|---|---|
| `user` | SSH login user; required on add. |
| `address` | SSH address (the tailnet/MagicDNS address Ansible and the fleet use); the machine name is used when empty. |
| `public` | Public address for services that face the internet: an IP literal or a DNS name of lower-case labels. A tailnet (100.64.0.0/10), private, loopback or link-local address is refused; `--public ''` unsets it. |
| `os`, `arch`, `cores` | Facts you set; `--cores default` unsets it. `os` `windows` is a plain Windows host (not WSL): the inventory gives it `ansible_shell_type: powershell` and puts it in the group `windows` only, never `bench`, `runner` or `services` whatever its roles, so only the plays written for it (nova-fleet `windows-runners`) reach it. |
| `runners`, `note` | CI runner count for a one-url github-runners run (`-e github_runner_url=...`; default 0); one line of notes. |
| `runner_scopes` | The machine's Linux and macOS GitHub Actions runners: `<url>=<count>[:[=]<label>+<label>][@<set>[/<group>]]`, comma-separated, as `windows_runners` (same form and checks). `:=<label>+<label>` (runner_scopes only) makes those labels the runners' whole list, with none of the role's own (`fleet`, the machine's roles, os and arch) beside GitHub's `self-hosted`, os and arch and the runner's name: a runner kept for one job (space's quiet frame-budget runner) then takes no job that asks for `bench` or `fleet`. `@<set>` (2 to 32 lower-case letters, digits and dashes, starting with a letter, ending with a letter or digit, never starting with `win`) is a second set of runners on the same url, named `<machine>-<set>-<i>`, and `/<group>` the GitHub runner group it registers into (an organization url only); runner_scopes only, each url and set once, and no two entries whose runner directories (`<owner>[-<repo>][-<set>]-<i>`) would be the same. Stored sorted by url, then set, with labels sorted; `''` is none. A machine with any is in the inventory's `runner` group. nova-fleet's `github-runners` play, run without `-e github_runner_url`, makes the machine's runners exactly these, and retires any other runner it finds there. |
| `windows_runners` | A WSL machine's Windows-side runners: `<url>=<count>[:<label>+<label>]`, comma-separated, the url `https://github.com/<owner>/<repo>` or `https://github.com/<org>`, the count 1 to 99. Stored sorted by url with labels sorted; `''` is none. nova-fleet's `windows-runners` play converges them. |
| `windows_admin_runners` | A WSL machine's Windows-side runners that run as a local administrator account, one per entry: `<url>=<account>:<label>[+<label>]@<workflow>`, comma-separated. `<workflow>` is required: the file name (`<name>.yml` or `.yaml`) in the repository's `.github/workflows` of the one workflow the runner runs; its job-started hook refuses every other job, and every job but a push, schedule or workflow_dispatch of `refs/heads/main`. The url is a repository, `https://github.com/<owner>/<repo>` (an organization is refused); the account a lower-case letter then at most 19 lower-case letters, digits and dashes (a Windows user name), never a Windows built-in account (`administrator`, `guest`, `defaultaccount`, `wdagutilityaccount`) or the machine's `user`, each account once, and no two entries whose `<owner>-<repo>-<account>` (compared without case) would share a runner directory; at least one label, never one GitHub gives runners (`self-hosted`, `windows`, `x64`, `linux`, `macos`, in any case), nor a label a job of the same repository could select on another runner (the machine's name and every label of its `windows_runners` and `runner_scopes`, with its roles, os and arch where it has `runner_scopes`; on any machine with a runner of the repository or its owner, that runner's labels and the machine's name; any other admin runner's label of the repository), refused on this write and on a write to the other runner, and the runner carries only these (GitHub adds `self-hosted`, `Windows` and `X64`). Its password is the nova-secrets value `NOVA_WINRUNNER_<ACCOUNT>_PASSWORD` (`-` as `_`) in the machine's seat. Stored sorted by url, then account, with labels sorted; `''` is none. nova-fleet's `windows-runners` play converges them (cmd/nova-fleet/README.md, "Windows runners run as a local administrator"). |
| `runner_env` | The environment the machine's GitHub Actions runners' services start with (every job inherits it): a JSON object of string values, default `{}`; a name is letters, digits and underscores, not starting with a digit. Values are literal, written per machine (`/home/alice/sdk/bin`, never `~` or a template). nova-fleet's `github-runners` play reads it from the inventory. |
| `runner_deploy_keys` | The read-only deploy keys the machine's runner login fetches private repositories with: `<url>=<SECRET>`, comma-separated, the url `https://github.com/<owner>/<repo>.git` (each once) and `SECRET` the name in the machine's nova-secrets seat that holds the key (never its value). Stored sorted by url; `''` is none. nova-fleet's `github-runners` play installs exactly these (`--tags deploy-keys`). |
| `admin` | The login the fleet's plays log in as for a step that needs root (`root`, or a login with sudo only the control node's key reaches), so `user` needs no sudo; not `user`; `''` is none (the plays log in as `user` for everything). Release nova-config with this column and apply `nova-config schema` before giving any row an admin. A Linux machine with one gets `nova_admin_login` and `ansible_connection: nova_ssh` in the inventory (nova-fleet's README, "The admin login"). |
| `wsl_host` | Makes the machine a WSL2 distro on another machine's Windows, kept with interop off (cmd/nova-fleet/README.md, "A WSL guest distro"): `<machine>:<port>`, the machine whose WSL2 distro (interop on) manages that Windows, and the port this distro's sshd listens on (1-65535, not 22: WSL2 distros share one network, and 22 is the host distro's). The distro's name on Windows is the machine's name; the machine has its host's address and os `linux`, and no `windows_runners` or `windows_admin_runners`. `''` is none. |
| `roles` | Comma-separated `bench`, `runner`, `services`, `git`, `infra`; default `bench`. `git` and `infra` say what a managed machine is (a git server; another tailnet box such as a mail or web front): each is its own inventory group, and the machine stays managed (never a worker, a runner or a seat). |
| `routes` | The devices or tools the machine has that a piece of work may need (a headset, a GPU, a phone on USB): comma-separated names of lower-case letters, digits and dashes, stored sorted; `''` is none. nova-config only records them; a scheduler such as nova-sprint reads them. |

```sh
nova-config machine add bench-a --user nova --os linux --arch amd64 --cores 16 --roles bench,services --actor ops --reason 'First machine'
nova-config machine set bench-a --note 'Example host' --actor ops
nova-config machine set bench-a --note 'Example host' --actor ops
nova-config machine show bench-a
```

```text
CONFIG ADD kind=machine name=bench-a rev=1
next: nova-fleet join bench-a
CONFIG SET kind=machine name=bench-a rev=2 changed=note
CONFIG SET kind=machine name=bench-a changed=none rev=unchanged
MACHINE name=bench-a address=- public=- user=nova os=linux arch=amd64 cores=16 roles=bench,services routes=- runners=0 runner_scopes=- windows_runners=- windows_admin_runners=- runner_env={} runner_deploy_keys=- admin=- wsl_host=- note="Example host" created=2026-11-05T23:51:58Z updated=2026-11-05T23:51:58Z services=-
```

`rev` is the history ID; `changed=` lists only the fields whose value differs.
The repeated `set` changed nothing, so it wrote nothing. Empty values print as
`-`; times vary.

## Services

A service is a program on a machine, run every N seconds or kept running. Set
`--every <seconds>` or `--keepalive true`, one of them. Same verbs as machines.
A service never fetches on a clock: an argv that names a fetcher (`git fetch|pull|clone`,
`rsync`, `curl`, `wget`, `mirror-refresh`) with a loop (`--loop`, `--every`, `watch`, `while`),
or with `--every` above 0, is refused. Fetch on an event (a push) or once per job.

| Field | Meaning |
|---|---|
| `machine` | An existing machine; required. |
| `argv` | JSON array of strings, program first; required. |
| `every`, `keepalive` | Interval in seconds (0 means none); keep it running, default false. |
| `enabled`, `env` | Default true; JSON object of string values, default `{}`. |
| `log` | Absolute path or `~/...`; empty uses `~/.local/state/nova/services/<name>.log` in the inventory. |
| `seat`, `keys` | For example a nova-secrets seat and secret names (never values) to hand the program. `keys` needs `seat`. Config only records them. |
| `url`, `aliases`, `description` | Where people reach it (an `http` or `https` URL), the other host names that serve the same page (a comma list), and one line saying what it is; each default empty. The [dashboard](#dashboard)'s index lists every service with a `url`. Nothing runs them. |
| `user` | The login the service runs as on its machine: a login name (a lowercase letter or `_`, then up to 31 of `a-z`, `0-9`, `_`, `-`), default empty for the fleet's own login; `root` is refused. A service with a `user` names no `keys` (the seat's key is the fleet login's) and no `log`: it logs to the journal (`journalctl -u nova-service-<name>`), since systemd opens a log file as root. The services play runs it as a Linux system unit with `User=`. |

```sh
nova-config service add hello --machine bench-a --argv '["/usr/bin/printf","hello\n"]' --every 60 --env '{"LANG":"C"}' --actor ops
nova-config service show hello
```

```text
CONFIG ADD kind=service name=hello rev=3
next: nova-fleet services --check
SERVICE name=hello machine=bench-a argv=["/usr/bin/printf","hello\n"] seat=- keys=- every=60 keepalive=false enabled=true env={"LANG":"C"} log=- url=- aliases=- description=- user=- created=2026-11-05T23:51:58Z updated=2026-11-05T23:51:58Z
```

Config starts nothing; the rows are data for your own tooling. `--json` on
`list`, `show` or `history` prints one JSON object (`result`, `facts`, `items`).
A `list` line prints an `env` or `runner_env` that holds keys as its size
(`runner_env="38 keys (run: nova-config machine show bench-a)"`); `show` and `--json`
print every key. `history` prints a `set`'s change to an environment one key
a line (`runner_env.TMPDIR: "/tmp" -> "/var/tmp"`, `null` for a key added or
removed).

## Friends

A friend is an AI that works on the fleet, named by its bus name. Same verbs as
machines.

| Field | Meaning |
|---|---|
| `harness` | What it runs in: `claude`, `codex`, `antigravity`, `grok`, `muse`, ...; required. |
| `model`, `note` | A label; one line of notes. |
| `pronouns` | Text; empty (stored as NULL) when unstated. |
| `enabled` | Default true. |

How many cards a friend works at once, and which, is a sprint's business, kept by nova-sprint. `add` and `set` take
`--width <n>` (at least 1) and `--tiers <list>` (comma-separated `flash`, `frontier`, `heavy`, `pro`, at least one),
which write the `width` and `tiers` columns of `config.friends` that nova-sprint reads; nothing in nova-config shows
them. Each flag is kept only until nova-sprint reads widths and tiers from its own store, and is removed in the release
that drops the columns.

A friend’s `harness` names its sign-in provider. Store the display name once with
`nova-config harness add <harness> --display_name '<display name>'`. Change it with
`nova-config harness set`. The harness ID supplies the label when no mapping exists.

`nova-config friend watch` streams a JSON directory immediately and after committed friend or harness
edits. It includes friend names, harness IDs, models, enabled flags and a shared provider-name map.
With `--output <path>` it atomically replaces a snapshot file. Run it under a service manager to
reconnect after a database outage. A new connection receives the complete current directory.

```text
nova-config friend add <friend> --harness <harness> --model <model> --pronouns she/her --actor ops
nova-config friend show <friend>
```

```text
CONFIG ADD kind=friend name=<friend> rev=4
FRIEND name=<friend> harness=<harness> model=<model> pronouns=she/her note=- enabled=true created=2026-11-07T01:55:27Z updated=2026-11-07T01:55:27Z
```

A friend's optional `--startup` object specifies its home repository (`repository`), absolute checkout path
(`home`), opening instructions (`prefix`) and ordered list of relative document paths (`files`). For example,
`--startup '{"repository":"git@git.example.net:team/reviewer.git","home":"/srv/reviewer","prefix":"Read the standing instructions.","files":["README.md"]}'`.
Use `--startup '{}'` to clear it. The registry stores the references. Session launchers read the documents at startup.

The repository is `https://github.com/<owner>/<repo>` or an ssh remote: `<user>@<host>:<owner>/<repo>.git` or
`ssh://<user>@<host>[:<port>]/<owner>/<repo>.git`, the user, the port and `.git` optional. The host is lower-case
letters, digits, `.` and `-`; https is for github.com only. Anything else is refused with the rule it broke. nova-config
checks the spelling only: which git hosts a session may reach is the launcher's own closed list, checked where it grants
the host.

The other fields grant access, and each is optional:

- `writable_dirs`: additional absolute workspace directories. An omitted or empty array grants only the working
  directory for project writes. Configure shared build or sprint directories on each friend that uses them.
- `readable_dirs`: read-only workshop directories.
- `github_ssh_alias`: Git fetch and push for the friend's repository through the named SSH host identity; the
  repository must be its `https://github.com/<owner>/<repo>` form. The host retains the private key.
- `bus_listener`: a loopback Redis endpoint (`127.0.0.1:<port>`) for the friend's own nexus message-bus listener on
  macOS. `bus_owner`, set to `nexus-server` alongside it, says the server owns delivery to the friend's inbox.
- `no_sandbox`: `true` runs a trusted Claude friend's commands as the Nexus host login. Omitted or false keeps the
  sandbox.

## Providers

A provider is a model API endpoint the fleet can call, named with lower-case letters, digits and dashes. Same verbs as
machines.

| Field | Meaning |
|---|---|
| `url` | The API base URL requests go to: `http` or `https`, with a host and no user, query or fragment; required. |
| `api` | The wire protocol it speaks: `openai` or `anthropic`; required. |
| `key` | The name of the secret holding its API key (letters, digits and underscores), never the key; `''` for none (a local endpoint). |
| `models_url`, `balance_url` | Where its model list and its balance are read, URLs as `url`; `''` for none. |
| `concurrency` | The most runs it takes at once; default 0, no cap. |
| `note`, `enabled` | One line of notes; default true. |

A refused `url` or `key` is never printed back: it may carry a password or be the key itself.

```sh
nova-config provider add provider-a --url https://api.example.com --api openai --key PROVIDER_A_API_KEY --models_url https://api.example.com/models --concurrency 8 --actor ops
```

## Models

A model the fleet can run, named `<provider>/<model id>` exactly as a harness names it: the part before the first `/`
is a provider's name, and the model id may itself hold `/`, `.`, `:`, `_` and `-` (`provider-a/org/model-1.5:q4`).
Same verbs as machines.

| Field | Meaning |
|---|---|
| `harness` | The harness it runs in: `opencode` (the default), `claude` or `codex`. It must speak its provider's `api`: `claude` speaks `anthropic`; `opencode` and `codex` speak `openai`. |
| `price_in`, `price_out` | Micro-dollars per million input and output tokens (US$3 per million is `3000000`). Left out, a price is unpriced, printed `-` (`null` in JSON), never 0; `0` is free; `default` unsets it. |
| `price_cache_read` | Micro-dollars per million input tokens read from the provider's cache; left out, they are billed at `price_in`. `default` unsets it. |
| `machine` | The one machine that serves it (a local model), an existing machine; `''` for any. |
| `note`, `enabled` | One line of notes; default true. |

A model's provider must exist, so add the provider first; a provider goes, and its `api` changes, only once no model
names it, and a machine goes only once it serves no model. The store holds the provider and machine a model names,
whoever writes.

```sh
nova-config model add provider-a/org/model-1.5:q4 --price_in 3000000 --price_out 15000000 --actor ops
nova-config model show provider-a/org/model-1.5:q4
```

```text
CONFIG ADD kind=model name=provider-a/org/model-1.5:q4 rev=6
MODEL name=provider-a/org/model-1.5:q4 harness=opencode price_in=3000000 price_out=15000000 price_cache_read=- machine=- note=- enabled=true created=2026-11-21T14:00:00Z updated=2026-11-21T14:00:00Z
```

## Rented boxes

A box rented by the hour from a provider, named as the machine it is or will be.
Same verbs as machines. Rented boxes are kept in a table of their own,
`config.rented`, which no release before this one reads: a box no play may
reach (one at `aws`, which is reached by ssh from the control node only and has
no tailnet, seat or secrets; or one asked for and not yet created) is in no
inventory, whichever release builds it. A `latitude` or `hetzner` box that joins
the fleet also gets a machine row, as an owned machine does. `nova-fleet rented`
lists them with what each has cost.

The store holds the rules that keep a box from billing unseen or being reached by
a play, whoever writes, a release before this one included: a rented record that
holds a `provider_id` or a `spot_request` is not deleted, nor the table emptied;
while it holds one, its name, provider and market stay, and a handle is given or
cleared, never replaced; one record per box and per spot request; no machine row
shares its name with an `aws` box (either way round, two writers at once
included). A record
may be written before its box exists (neither handle yet): renting writes the
record first, then makes the box.

| Field | Meaning |
|---|---|
| `provider` | `latitude`, `aws` or `hetzner` (Hetzner Cloud: billed by the hour up to a monthly cap; `price` is still its US dollars an hour, and a box kept on purpose has `standing` and no `return_by`); required. A store made before `hetzner` takes it once `nova-config schema` is applied again: the provider check, `rented_provider_check`, is replaced. |
| `provider_id` | The box's id at its provider (a Latitude server id, an AWS instance id, a Hetzner Cloud server id). A rented box is not removed while it has a `provider_id` or a `spot_request` (a spot request with no box yet, or one left after its box went, can still fulfil a billing box); once each is gone at the provider, clear it, then `remove`. |
| `market`, `spot_request` | `aws` only, and an `aws` box needs `market`: `on-demand` or `spot`, and a spot box's spot request id (refused unless `market` is `spot`). |
| `address`, `user` | What ssh reaches it at, and as whom. |
| `price`, `price_from` | US dollars an hour, a decimal such as `4.06`, and where it came from: `provider` (read from the provider) or `recalled` (not read: given by hand). One without the other is refused. |
| `purpose` | One line: what the box is rented for; required. |
| `rented_by`, `rented_at`, `return_by` | Who rented it, when, and when it is to be returned: RFC 3339 times, written back in UTC; `rented_by` and `rented_at` are required, and a `return_by` before `rented_at` is refused. A record with neither `return_by` nor `standing` is refused: `nova-fleet rented reap` returns the box at `return_by` unless `nova-fleet rented renew` moved it. |
| `region` | Where its handles live: the AWS region, or the provider's location. |
| `resources` | The other handles the box holds that can bill, a comma list: AWS ids (`eipalloc-`, `vol-`, `snap-`, `ami-`, `sfr-`), or `primary_ip:<id>` at `hetzner`. A record that holds any is not removed, like one with a `provider_id`. `nova-fleet rented reap` returns exactly these, the `provider_id` and the `spot_request`, and nothing else. |
| `standing` | One line: why the box is kept on purpose (a standing box, an image kept for benches). A standing record is never returned by the clock and needs no `return_by`; `nova-fleet rented check` still matches its handles at the provider. |
| `renewal` | One line written by `nova-fleet rented renew`: who moved `return_by`, when, and why. |
| `closed` | One line written by `nova-fleet rented reap` as it returns the box, just before the record is removed: when, and the final cost. |

```text
nova-config rented add spill-1 --provider aws --provider_id i-0abc --market spot --spot_request sir-1 --address 203.0.113.7 --user ubuntu --price 0.59 --price_from provider --purpose 'load pair rows' --rented_by alice --rented_at 2026-11-13T05:00:00Z --return_by 2026-11-13T09:00:00Z --actor ops
nova-config rented add virtualgo --provider hetzner --provider_id 12345678 --price 0.016 --price_from recalled --purpose 'Virtual Go game backend' --rented_by alice --rented_at 2026-12-14T15:00:00Z --actor ops
```

## Reading the rows from Go

This source tree provides `github.com/mas-bandwidth/nova-tools/v2/modules/config`
(package `config`). When importing a released module, use the package path
documented by that release. The package reads the rows through the same query
the `list` verbs run: `Open(ctx, dsn, password)`, then `Machines`, `Friends`,
`Services`, `Providers` or `Models` on the `*Store`, or `Snapshot` for all five
from one instant. The row types carry the field names `--json` prints; a
model's unset price is a nil `*int`. It only reads; write through nova-config,
which keeps the history.

```go
st, err := config.Open(ctx, os.Getenv("NOVA_PG_DSN"), os.Getenv("NOVA_PG_PASSWORD"))
if err != nil {
	return err
}
defer st.Close()
friends, err := st.Friends(ctx) // []config.Friend, in name order
```

## History

```sh
nova-config history machine bench-a --max 1
```

```text
HISTORY at=2026-11-05T23:51:58Z actor=ops kind=machine name=bench-a op=set rev=2
  note: "" -> "Example host"
CONFIG HISTORY rows=1 more=true
```

Filter by `machine`, `service`, `friend`, `provider`, `model` or `rented`, then by name. `--since` takes `90m`, `7d` or
an RFC 3339 time. `--max` defaults to 20; 0 means all. `more=true` means the cap
left some writes out.

## Inventory

```sh
nova-config inventory --host bench-a
```

`--list` (the default) prints Ansible JSON: every machine is in `all`, and its
roles put it in `bench` or `services`. A `runner` role, a positive runner
count or any runner_scopes adds `runner`. A machine with no roles but `git` or `infra`, no runners, no runner_scopes, no
windows_runners and no windows_admin_runners (and not a plain Windows host) is in `managed` (and in `git` or `infra`
when its roles say so): a tailnet box with a name
to ssh to and nothing more, never a worker, a runner or a seat (cmd/nova-fleet/README.md, "Inventory"). Every group
is printed, an empty one as `"hosts": []`. `--host <name>` prints one host's variables:
`ansible_host`, `ansible_user`, `runners`, `nova_services` (always a list of the
service fields) and, when set, `nova_os`, `nova_arch`, `nova_public`, `cores`, `nova_runner_scopes` and `nova_windows_runners` (each a list of
`{url, count, labels}`), `nova_windows_admin_runners` (a list of `{url, account, labels, secret, workflow}`, `workflow` `<owner>/<repo>/.github/workflows/<file>@refs/heads/main`, `secret` the
nova-secrets name of the account's password; a store holding an admin runner label another runner of its repository carries refuses the inventory) `nova_runner_env` (the `runner_env` object) and `nova_runner_deploy_keys` (a list of `{url, secret}`); with an `admin`, on a machine not darwin or windows, `nova_admin_login` and `ansible_connection: nova_ssh`; a WSL guest (`wsl_host` set) gets `ansible_port` (its sshd's port) and `nova_wsl_host` (its host's name), and that host `nova_wsl_guests` (a list of `{name, user, port}`, sorted by name). The inventory is refused while a guest names no machine row or another guest, has an address or os other than its host's, or takes a port another guest of its host has.
`argv`, `env` and `runner_env` values and `log` are printed as `{"__ansible_unsafe": ...}`, so
Ansible reads them as data and never as a template. The local host (the first label of the hostname,
lower-cased) gets `ansible_connection: local`. As an Ansible script, use
a file containing `exec nova-config inventory "$@"`.

## Dashboard

`dash` serves two read-only web pages over the rows, in the style of the
nova-sprint dashboard, until a listener fails. It writes nothing.

![The fleet page](../../docs/assets/nova-config-dash-fleet.png)

![The index page](../../docs/assets/nova-config-dash-index.png)

```sh
nova-config dash --listen 127.0.0.1:8091 --index-listen 127.0.0.1:8092 --health ~/.local/state/nova/health-last.txt --peers ~/.local/state/nova/tailscale-status.json --month-ceiling 1000
```

```text
CONFIG DASH OK fleet=http://127.0.0.1:8091/ index=http://127.0.0.1:8092/ every=10s
```

- The fleet page, at `--listen`: one row per machine with its OS and
  architecture, cores, roles, its runners counted by owner or repository, whether
  it is online on the tailnet (from `--peers`), and its line in the last health run (ok, fail with what is
  wrong, or unreachable; the disk report; the last housekeeping run). Then the
  rented boxes, each with its price, when it was rented, its `return_by` and the
  time left (overdue in red), and what it has cost this month; the month's total
  counts the boxes returned this month from the history, and `--month-ceiling`
  (US dollars) is the line it is shown against. Then the managed hosts (no role,
  no runner: the inventory's `managed` group) with the services each serves.
- The index page, at `--index-listen`: every service with a `url`, its
  description, its url and aliases as links, its machine, and up or down from a
  HEAD of the url (any answer below 500 is up; a redirect is not followed).

A page shows only the fields named here. A note, an argv, an environment, a seat,
keys, deploy keys, a provider id or spot request, an address or public address,
a user and a rented box's purpose never reach a page. `--health` names a file
holding the output of the last `nova-fleet health` run, as whoever runs it saves
it; without it the health column is empty. Its lines are read to the shapes the
health play writes: a failure reason it does not write shows as `another reason
(read the health run)`, sshd's own words are not copied, and a housekeeping line
shows only its time, reason, what it removed and when it ended.

`--peers` names a file holding `tailscale status --json` as the dash's machine
sees it, which whoever runs the dash rewrites often (every 30 seconds, say; the
server never runs `tailscale` itself). A machine is online or offline as the
peer whose `DNSName` begins with the machine's name (case aside); a peer's
`HostName`, which any device may share, names it only when it has no `DNSName`.
The file's own machine (`Self`) is online, an offline peer's `LastSeen` is shown
in UTC (dropped when it is not an RFC 3339 time: nothing else of the file reaches
a page), and two peers of one name are online if either is. A
machine no peer names is unknown, and so is every machine when the file was
written more than two minutes ago (the page says the file is stale) or is not
given. A file that does not parse keeps the last good one and says so in a chip.

The pages ask for their data once a second, and a request is answered from the
copy the server last made: no request reaches the store, the disk or the network.
The server reads the store, the health file and the peers file at most every
`--every` (default 10s, at least 2s) and probes (a HEAD of each url, 8 at a time, 4 seconds each, a round at most a minute) at most once a
minute, apart from the reads so a slow round never delays them, and only while a
page was asked for in the last minute; with nobody looking it reads nothing. A
read that fails keeps the last rows and says so in a chip. `/healthz` answers 503
when the data is older than five minutes while a page is open. The server speaks
plain HTTP, answers only GET and HEAD, and has no login: put it behind a proxy
that adds TLS and limits who reaches it.

## Refusals

Exit 0 is done (and `-h`), 1 a refused row operation, 2 a bad invocation or
connection failure. Missing or invalid flags and the store DSN are checked together before connecting.

| You see | Do this |
|---|---|
| `machine add: machine bench-a exists; use: nova-config machine set bench-a` (1) | Use `set`. |
| `machine remove: machine bench-a still runs services hello; ...` (1) | Remove or move its services first. |
| `service add: service x has neither --every nor --keepalive; ...` (2) | Give exactly one of them. |
| `service add: service x names secrets (--keys A) and no --seat ...` (2) | Add `--seat` or drop `--keys`. |
| `service add: service x fetches on a clock (git pull with --loop); fetch on an event (a push) or once per job, never on a clock ...` (2; `set` 1) | Drop the loop flag and `--every`; run the fetch from the job or the push hook that needs it. |
| `friend set: friend <friend> has --width 0; ...` (1) | Give `--width 1` or more. |
| `model add: model provider-b/model-1: no provider provider-b; ...` (1) | Add the provider first. |
| `model add: model provider-a/model-1: harness claude speaks anthropic and provider provider-a speaks openai; ...` (1) | Give a harness that speaks the provider's api, as the line says. |
| `provider remove: provider provider-a is still named by models provider-a/model-1; ...` (1) | Remove those models first; a `set --api` their harnesses do not speak is refused the same way. |
| `friend remove: friend <friend> is still named by config.sprint; ...` (1) | Change the row that names it first. |
| `friend set: friend <friend> was changed or removed by another write since it was read; nothing written; run: nova-config friend show <friend>, then repeat the set` (1; also `remove`, any kind) | Read the row again, then repeat the write if it still applies. |
| `machine list: NOVA_PG_DSN carries a password; ...` (2) | Move the password to `NOVA_PG_PASSWORD`. |
| `inventory: takes --list or --host <name>, not both; ...` (2) | Give one. |
| `inventory: no machine row named nope; ...` (1) | Check the name. |
| `inventory: service x has corrupt argv (...); run: nova-config service set x --argv <value>` (1) | Fix the corrupt field. |
| `friend set: friend <friend>: the store refused the row: ...; run: psql "$NOVA_PG_DSN" -c '\d config.friends'` (1) | Read the store's constraint, then give a value it takes. |
| Connection, login or missing-table error (2) | Follow the `psql`, `createdb` or `nova-config schema` command printed on the line. |

## Guarantees and limits

- A row write and its history row happen in one transaction.
- A `set` or `remove` writes only the row as it read it: one changed or removed by another write in between is refused, and nothing is written.
- A `set` that changes nothing writes no history.
- Every command gives up after 30 seconds.

Clean up:

```text
nova-config friend remove <friend> --actor ops
```

```sh
nova-config model remove provider-a/org/model-1.5:q4 --actor ops
nova-config provider remove provider-a --actor ops
nova-config service remove hello --actor ops
nova-config machine remove bench-a --actor ops
pg_ctl -D "$work/pg" -m fast stop
rm -rf "$work"
```
