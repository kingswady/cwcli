# cw — the platform from your terminal

`cw` reads your projects, apps, servers, installed services, backups, restore points and runs through the
platform's customer API, and backs an app up, restarts it or retries a failed run when you ask it to (see
[Changes](#changes)), and puts this computer on your servers' VPN ([VPN](#vpn)). Nothing else it does changes
anything.

## Install

macOS and Linux:

```bash
curl -fsSL https://www.cloudwady.com/install.sh | sh
curl -fsSL https://www.cloudwady.com/install.sh | sh -s -- --version v1.0.0 --dir "$HOME/bin"
```

The script downloads the release for your machine, checks its SHA-256 against the release's `checksums.txt`,
and installs `cw` into `/usr/local/bin` if you can write there, `~/.local/bin` otherwise. It never uses sudo.
Your platform serves the same script at its own address, and then tells you the matching `cw login --url`.

Homebrew (macOS):

```bash
brew install kingswady/tap/cw
```

Windows (PowerShell):

```powershell
irm https://www.cloudwady.com/install.ps1 | iex
```

It checks the download against `checksums.txt` too, installs `cw.exe` into `%LOCALAPPDATA%\Programs\cw` and puts
that folder on your PATH (open a new terminal afterwards); `$env:CW_VERSION = "v1.0.0"` before it picks a
release. By hand: download `cw_windows_amd64.zip` from the [releases](https://github.com/kingswady/cwcli/releases).

From source (Go 1.26+, or Docker): `make build` → `bin/cw`; `make docker-dist` builds every platform. How the code is laid out:
[docs/ARCHITECTURE.md](docs/ARCHITECTURE.md).

## Update

```bash
cw update            # to the latest release, checked and swapped in place
cw update --check    # only look
```

When a newer release is out, cw says so after a command, at most once a day, and in a terminal asks
`Update now? [Y/n]`. Never in CI or when its output goes to another program; `CW_NO_UPDATE_CHECK=1` turns it
off. Installed with Homebrew, it tells you to run `brew upgrade cw` instead.

Every release's `checksums.txt` is signed. `cw update` installs a release only when that signature verifies
against the release key built into cw, and the archive matches its checksum, so a release file replaced on
the way, or on the release page, is refused.

**From cw 0.7.0 or older:** those versions look for releases at the repository's old address and cannot find
them. Update once by hand, then `cw update` works again:

```bash
CW_DOWNLOAD_BASE=https://github.com/kingswady/cwcli/releases cw update
```

## Tab completion

```bash
source <(cw completion bash)                           # in ~/.bashrc
source <(cw completion zsh)                            # in ~/.zshrc, after compinit
cw completion fish > ~/.config/fish/completions/cw.fish
```

Tab completes commands, `show`, each command's flags and the values some flags take (`--env`, `--edition`,
`--source`, `--ssl`, `--color`). It never asks the platform, so it answers at once, also offline.

## Log in

Create a token in the dashboard under **My Settings → API Tokens**: choose its namespaces and what it may
read. The token is shown once.

```bash
cw login                                   # paste the token; it is not echoed
cw login --url https://your.platform.host  # a platform other than www.cloudwady.com
echo "$TOKEN" | cw login --with-token      # from a script
cw whoami
cw namespaces                              # the codes --namespace takes, and your level in each
```

A later `cw login` goes back to the platform you last logged in to, and says so; `--url` picks another.
`cw use` lists the platforms you logged in to and `cw use <address>` switches between them — each keeps its own
token. `cw whoami` shows when the token expires, and every command warns in its last week.

The token is kept in the system keychain (macOS Keychain, Windows Credential Manager, the Secret Service on
Linux). Where there is none, it goes to a file only you can read, next to `cw`'s config. `cw logout` forgets
it, and deletes the key cw signs in to servers with; revoke the token in the dashboard if it may have leaked.

## Read

```bash
cw projects                      # with their environments and how many apps run there
cw projects show acme
cw apps                          # the token's apps (deleted and disabled ones only with --all)
cw apps --search shop            # name contains "shop", any case
cw apps --env production --version 19.0 --edition enterprise
cw apps --server prod-1 --project acme --show-url
cw apps show shop                # by name or id: every URL, every repository at its commit, its base image
cw urls --ssl expiring_soon      # apps' URLs: certificate and the outside-in check
cw servers
cw installers --server prod-1
cw backups --app shop            # OFFSITE: copies on external storage, of those made
cw backups show bkp_9m2x7k4q8tzn # on the server or not, verified, each off-site copy
cw backups check bkp_9m2x7k4q8tzn # ask its server now: done (0), still at it (4), failed (1)
cw runs --app shop --state error
cw runs show run_4n8x2k7q9mzt    # steps, and why a failed step failed
```

`cw apps show` lists each URL with its certificate (TLS, when it expires) and the platform's last check from
outside (CHECK: passed, or failed with its reason), and each repository with its branch, the commit the server
runs (DEPLOYED), the branch's newest one (HEAD) and whether they are the same. An app being upgraded to a new
Odoo version says so, and which app the upgrade made. Its base image (Python, its libraries, the start script)
shows the tag, the build the app runs (or "not recorded yet": its next Deploy or Update records it), the
tag's newest build and when the platform first saw it, and whether `cw apps update-base-image` may move it now:
the build it would move to, or why not (it waits for a development or staging app of the project to run the
newer build first, it already runs the newest…).

A backup stays running after its steps until its server reports it done; `cw backups check` asks the server now,
as the dashboard's Check status does (one check a backup every 20 seconds). A script can loop on its exit code.

A run that failed but will be retried automatically shows as `retrying`, not `error`: it has not failed yet.

STATUS says whether an app or installer runs, as last seen on its server (`online`, `off`, `asleep` or `standby`
when off on purpose, `unknown` when it was not seen for 30 minutes); STATE says where its runs left it: `deploy`
also when its last update failed and changed nothing, which `cw runs list` shows.

## Restore points

```bash
cw restore-points shop           # newest first
cw restore-points shop --json
```

What each change to the app did — the commits it moved, how many modules its update migrated, the backup taken
before it — and the way back. OUTCOME `failed, kept as it was` is an update that failed and left the app as it
was; UNDO `instant until …` means the database from before the change is still held, so undoing it is a rename,
not a restore. Roll back from the dashboard (cw does not roll back).

### Names several records share

An app, server or installer can be named by id or by name. An id is the one cw lists, three letters for the kind
and twelve characters (`app_7k2m9xq4pzta`); the numbers cw showed before still work for now, with a warning.
When several share a name, cw lists them and asks for one — or narrow the name with the same filters the list takes:

```bash
cw apps show v19-0 --project internal --env production
cw servers show prod-1 --namespace acme
cw installers show grafana --server prod-1
```

Commands that name an app — `--app` on `backups`, `runs` and `urls`, `cw logs <app>` and
`cw restore-points <app>` — take `--project`, `--env`,
`--server` (id or name), `--version` and `--edition` to narrow which app the name means:

```bash
cw backups --app v19-0 --project internal
cw runs --app v19-0 --env production --state error
cw logs v19-0 --project internal --follow
```

They only pick the app; they never filter the backups or runs themselves, and `--state` stays the command's own
(the runs' state, not the app's). `--namespace` narrows both. An id is taken as given. If nothing matches, cw
says which filters it applied; if several still do, it lists them and the flags left to narrow with.

Every read command takes `--json` (the API's own response, for `jq`), `--namespace <code>`, `--limit`,
`--offset` and `--color auto|always|never` (coloured in a terminal unless `NO_COLOR` is set). `apps`, `servers`
and `installers` leave deleted and disabled records out unless `--all`. A token never sees more than its namespaces and your own access, whatever you ask for.

## What needs attention

```bash
cw attention                    # the dashboard's "Needs attention", with the apps, URLs and runs behind it
cw attention --namespace acme --json
```

Apps in error, production backups critical, missing or stale, TLS certificates expired or expiring, and runs
that failed in the last day — the same rules and counts as the dashboard, so the two never disagree. It exits
`3` when something needs attention and `0` when nothing does, so a script or a cron job can act on it:

```bash
cw attention > report.txt || mail -s "CloudWady needs attention" ops@example.com < report.txt
```

The token needs **Attention** in what it can read; add it to an existing token by editing the token.

## Logs

```bash
cw logs shop                         # the newest 200 lines of the last hour
cw logs shop --since 15m --grep ERROR
cw logs shop --limit 2000            # up to 2 000 lines, up to a day back
cw logs shop --follow                # keep printing new lines (Ctrl-C to stop)
cw logs shop --source restore        # the log of its last restore
cw logs shop --source upgrade        # the log of its version upgrade's stages
cw logs shop --source main,setup     # several logs at once, each line named by its log
```

The app's logs, from the platform's log store — only that app's lines, secrets masked. `--source` picks which:
`main` (the Odoo log, the default), `setup`, `restore`, `backup`, `transfer`, `upgrade`, `script`, or `all`. `--grep`
matches text, any case. The token needs **Logs** in what it can read.

## Changes

```bash
cw backup shop                   # back the app up now (--format dump: the database only)
cw restart shop                  # restart it
cw runs retry run_4n8x2k7q9mzt   # run a failed run again, from the step that failed
cw apps update shop              # latest code: pulled, rebuilt, the modules the pull changed updated
cw apps update shop --quick      # pull and restart on the same image (--modules none: no module update)
cw apps update shop --tests --test-tags /sale  # …running those Odoo tests, for this update only
cw apps update shop --tests --hold             # …held until its tests pass: a failing test leaves the app as it was
cw apps update shop --clean-database           # …on an empty database: you type the app's name
cw apps update-modules shop sale stock  # odoo -u of those modules, the code as it is
cw apps update-base-image shop   # the newer base image build cw apps show offers; code and modules stay
cw maintenance shop on           # the maintenance page for its users, until: cw maintenance shop off
cw backups import ./acme.zip --app shop  # restore a backup file from this computer into the app
cw restart shop --wait           # …and follow the run until it ends
```

Each asks first, naming the app, its project and environment: `Restart shop (Shop / staging)? [y/N]`. A
change to a production app, or an update on a clean database, is confirmed by typing the app's name; a backup,
which changes nothing in the app, by y.
From a script — no terminal to ask in — pass `--yes`, or cw refuses (exit 2).

- **Backup** does what the dashboard's Backup does. When a backup of the app already runs, cw says so and
  starts nothing; `--wait` then follows that one, and ends with what it made: size, format and where it is kept.
- **Restart** is refused while an update, a backup or a restore of the app runs: it never cancels them.
- **Retry** is refused while an automatic retry is due in a few minutes (`--now` retries anyway), or when a
  newer run of the same record exists.
- **`cw apps update`**, **`cw apps update-modules`** and **`cw maintenance`** are refused while something runs on the app, as restart
  is, and while a version upgrade holds it. `--modules` picks what an update's module update covers:
  `changed` (the default, what the pull changed), `configured` (the app's own scope) or `none` (`--quick`
  only). A production app is backed up first, in the same queue — the dashboard's default; `--no-backup`
  skips it, `--backup` asks for it elsewhere (`--backup-format dump`: the database only). With `--wait`, cw
  follows the backup, then the change; a failed backup leaves the app unchanged. `cw update` is cw's own
  update only: `cw update shop` says to use `cw apps update shop`.
- **An update's build options** are the app's own settings (Run Odoo Tests, Hold the Update Until Tests Pass,
  Coverage, Clean Database in its Automation settings) unless a flag says otherwise, for that update only —
  the app keeps its settings, as with the dashboard's Build dialog: `--tests` / `--no-tests`,
  `--test-tags /sale,-slow` (Odoo's `--test-tags`; it implies `--tests`), `--hold` / `--no-hold`,
  `--coverage` / `--no-coverage`, `--clean-database` / `--no-clean-database`. The tests of an app already
  deployed in development or staging run first on a copy of its database; `--hold` makes a failure there stop
  the update before the maintenance page, the app untouched. Production never runs tests, coverage or a clean
  database, and the hold and coverage run only with tests: the platform refuses those, and cw does before
  asking where it can tell (a production app, `--hold --no-tests`, `--coverage --no-tests`). A hold on
  production would hold nothing (the platform takes it and runs no tests), so cw refuses `--hold` there too.
  `--quick` takes none of them. `--clean-database` drops the app's database and installs it again, in
  development or staging: cw asks you to type the app's name, even with `--yes`; from a script,
  `--confirm <app name>` types it ahead. A platform from before build options, or from before the hold, says
  which of them it does not take yet, and nothing is changed.
- **`cw apps update-base-image <app>`** moves the app to a newer build of its base image (Python, its
  libraries, the start script) — the dashboard's Update Base Image; its code and modules stay as they are, and
  it is rebuilt and restarted behind the maintenance page. An update builds on the base image the app records,
  so this is the only way it moves (cw 0.21.0 dropped `--pull-base-image`). Development takes the tag's newest
  build, staging the one a development app of the project runs, production a staging app's. cw reads the app
  first and asks with both builds: `Update the base image of shop: base-19.0 sha256:3f2a9c81d0e4 →
  sha256:b71e04c9a5f2 (Shop / staging)? [y/N]`; when there is no build to move to, it says why and changes
  nothing (exit 1). It sends the build it showed, so a build that changed since (an earlier environment moved
  again, a newer build came out) is refused, not moved to; `--build sha256:…` pins the one a script saw. With
  the app's tests on, in development and staging they run first on a copy, and with Hold the Update Until
  Tests Pass a failure holds the move. Refused while something runs on the app; `--wait` follows the run.
- **`cw backups import <file> --app <app>`** replaces the app's database with a backup file from this
  computer: an Odoo backup `.zip` (from Odoo's database manager or Odoo.sh, with or without the filestore), a
  `pg_dump` custom dump (`.dump`) or plain SQL (`.sql`, `.sql.gz`); the platform reads which from the content.
  The file goes in pieces straight to the app's server, its progress shown in the terminal; a dropped
  connection resumes where it stopped, and Ctrl-C stops the upload and removes what got there. Then the
  platform imports it — a file that is not an Odoo backup, is damaged or comes from another Odoo version than
  the app's stops there, the app unchanged — and restores it. A staging or development app always gets a
  neutralized copy (outgoing mail, scheduled actions and payment providers off); a production app gets its data
  as it is. `--reset-admin-password` and `--update` are the restore's options. With `--wait`, cw follows the
  import, then the restore. The file stays among the app's backups, marked imported. The token needs both
  `apps.upload` and `apps.import`, and the server's DownloaderWady 1.1.1 or later.

`--wait` prints each step as its state changes — and, for a long backup, what the watcher on the server
reports until it is done ("Watcher: Dumping the database") — and exits `0` when the run is done, `1` when it failed, `4`
when it is still going after `--timeout` (default `30m`); Ctrl-C stops waiting, not the run. Without
`--wait`, cw prints the run's id: `cw runs show <id>` follows it.

A change is sent once: cw gives each command one request key and reuses it when it has to ask again (a rate
limit, a lost connection), so the platform acts once however often the request arrives.

The token needs the function ticked in My Settings → API Tokens (they are listed under Changes, unticked by
default, and a token that can make changes lives at most 30 days). What a change may touch is your access
level in that environment, as in the dashboard. Platforms open changes through the API to their customers
separately from reading; until then cw says they are not open to your account.

## Sign in to a server

```bash
cw servers ssh web-1                     # the server's shell, as odoo
cw servers ssh web-1 -u root             # root
cw servers ssh web-1 -u root -- df -h    # a command, as root
cw servers ssh web-1 -u root --reason "disk full on /var"   # say why, in the owners' email
```

`cw servers ssh` signs in from this machine with a certificate the platform signs for it. By default it opens the
server's shell as odoo, the dashboard's server shell; that takes terminal access to the server. `-u root` asks for
root, which takes an operator or an Admin of the namespace that owns the server's cloud provider. A command after
`--` needs `-u root`: the odoo shell opens a shell only. A root certificate is emailed to the server's owners (to
the operators for staff); `--reason` says why in that email (it needs `-u root` and a platform that takes reasons),
and always asks for a new certificate, so that the email goes out. A certificate lasts as long as the server's
setting says (15 minutes by default); cw keeps it per server and account and asks again once it runs out. When ssh
fails with a kept certificate (a revoked one is refused until it runs out, and ssh says only "Permission denied"),
cw lets it go: run the command again for a new one. While the platform does not answer, cw still uses it where
there is no other way in. (Before cw 0.18.0 this was `cw ssh`, which signed in as root.) The token needs `whoami`
and `servers.ssh_certificate` ticked.

### Approve this computer

cw signs in with an SSH key of its own, which it makes on this computer: one per platform, in cw's folder. It
opens nothing by itself: no server knows it, and the platform signs a certificate for it only once you approved
the computer. The first `cw servers ssh` or `cw apps ssh` asks for that:

```
cw: www.cloudwady.com does not know this computer yet: approve it once in the browser, as ana@acme.test, when it shows the code 7F3A-91C2
cw: opening https://www.cloudwady.com/…
cw: waiting for the approval by ana@acme.test, 5 minutes at most (Ctrl-C stops)
```

Approve it there, signed in as the account cw names, with your password and two-factor code, when the page shows
the same code; cw then goes on with the sign-in. In a script cw does not wait: it prints the address and the code,
and fails. The address can be opened on any computer.
My Settings → SSH Keys lists your computers; one you remove there gets no more certificates. `cw logout` deletes
the platform's key from this computer.

**cw reads no key file of yours** but the one you name for the time the platform is down, and only then. The `ssh`
it starts still follows your `~/.ssh/config`, so a `ProxyJump` there goes on working. It signs in with the
certificate or not at all: a key you named there is not tried when a server refuses it.

### When the platform does not answer

A certificate is signed per sign-in, so there is none to be had while the platform is down. For that time you can
link your own key to a server (My Settings → SSH Keys): the server then takes the key itself, for root only, until
you remove it or the end you chose while linking has come. Whoever may ask for root there may link one.

| The platform                                                                   | What `cw servers ssh` does                                                 |
| ------------------------------------------------------------------------------ | -------------------------------------------------------------------------- |
| signs a certificate                                                            | signs in with it                                                           |
| does not answer: no connection, silent for 15 seconds, or a page not its API's | signs in with a certificate it kept, else (`-u root`) with your linked key |
| breaks down over the request (HTTP 500)                                        | the same                                                                   |
| refuses                                                                        | stops; the linked key is not tried                                         |

The linked key is the one `--key` names, else the path in `CW_SERVER_SSH_<server id>` (the id `cw servers` lists),
else the path in `CW_SERVER_SSH`. cw does not look for a key itself, so set the variable while all is well:

```bash
export CW_SERVER_SSH=~/.ssh/id_ed25519   # in your shell's profile (Windows: setx CW_SERVER_SSH <path>)
```

With none set, cw says which key is linked to the server and stops.

With each new certificate the platform also tells cw which servers hold a key of yours; cw keeps that list, and says
when a server is new on it: `your key "laptop" is linked to web-1`, with the line to add when no variable is set. So
after linking, sign in with cw until it says so: at the latest when the certificate it keeps has run out, or at once
with `-u root --reason "linked my key"`, which always asks for a new one. Without the platform, a server is found by
its id or name in that list (one that is not linked by its id only, while cw keeps a certificate for it), and its
host key is checked against the one the platform gave. Without `-u root` cw does not use the linked key and says to
add it; `--reason` reaches nobody.

When no key of yours is linked to a server where you may link one, cw asks once whether to open the page for it, and
again when a link is about to end. Without an answer within 10 seconds it signs in as before. It does not ask in
a script or with a command after `--`; on Windows it prints the address instead. `cw apps ssh` has no such way in.

### An app's shell

```bash
cw apps ssh shop                 # bash in the app's container
cw apps ssh shop --shell         # Odoo's shell on its database
```

`cw apps ssh` opens what the dashboard's app shell opens, from this machine, with a certificate signed the
same way, on a computer you approved. It takes Developer Plus outside production, Maintainer or Admin on
production. The certificate opens that shell only, so a command after `--` is refused. cw keeps it per app and mode
for as long as the app's server's setting says. The token needs `whoami`, `apps.get` and `apps.ssh_certificate`
ticked.

## VPN

```bash
cw vpn add                        # this computer on the namespace's VPN: a key made here, its file written
cw vpn add --namespace acme --name "work laptop"
cw vpn config                     # its file again: servers added, or ones you may sign in to now
cw vpn list                       # your devices; * marks the ones whose key is on this computer
cw vpn remove laptop              # take a device off the VPN (--yes from a script)
```

A namespace's servers run WireGuard, and each person reaches the ones they may sign in to. `cw vpn add` makes a
key pair on this computer, sends its public half, and writes the namespace's file into cw's folder, one folder per
platform (`~/.config/cw/vpn/www.cloudwady.com/` on Linux, `~/Library/Application Support/cw/vpn/www.cloudwady.com/`
on macOS), with the private key beside it, both readable by you only. The file lists the servers, each at its VPN
address, and is named for the tunnel it makes: the namespace's code, or where that is longer than WireGuard's 15
characters, the code cut with the namespace's number after it. cw runs no tunnel: bring it up with
`sudo wg-quick up <file>`, or import the file into the WireGuard app. The servers take a new device within a few
minutes.

The private key never leaves this computer; the platform keeps the public one only, so a lost file is a new
device. Once cw keeps a key where the namespace's goes, `cw vpn add` refuses a second one unless `--force`, which
replaces it (the old key's device stays until you remove it). A server added to the namespace, or a grant given,
changes the file: `cw vpn config` writes it again with the key kept here and says which servers it adds or takes
away; a tunnel that is up keeps the old ones until you restart it or apply the file with `wg syncconf`.
`cw vpn remove` asks first; removing this computer's device deletes its key and file here too, so take its tunnel
down before. cw writes no file that sets a command for wg-quick to run (`PostUp` and the like).

The VPN is the way to a server's SSH; the certificate still decides who signs in, so `cw servers ssh` and
`cw apps ssh` work as before. Without `--namespace`, `cw vpn add` takes the token's only namespace. The token
needs `whoami` (it names the namespace's file), `vpn.devices`, `vpn.devices.add`, `vpn.devices.remove` and
`vpn.config` ticked.

## AI agents (MCP)

`cw mcp` serves the platform's tools to an AI client over stdio, with the token you logged in with:

```bash
claude mcp add -s user cloudwady -- cw mcp   # Claude Code, in every project
```

```json
{ "mcpServers": { "cloudwady": { "command": "cw", "args": ["mcp"] } } }
```

The agent gets the same functions as the CLI — projects, apps and their URLs, servers, installed services,
backups, restore points, runs, logs and what needs attention — limited to the token's namespaces and what it
may read, plus prompts such as `triage` and `why_failed`. A client that speaks HTTP can connect to
`https://www.cloudwady.com/mcp` directly, with the header `Authorization: Bearer cwk_…`.

**Changes (back up, restart, retry)** are offered only to clients that can show a confirmation form (MCP
elicitation), e.g. Claude Code, and only when the token holds them. Each one asks you in your client first —
"Restart shop (Shop / staging)?", and for a production app its name typed — and runs only once you said yes;
declining does nothing. The answer comes from that form, never from the agent. A client speaking MCP
2026-07-28 does the round trip itself; for an older (2025) client `cw mcp` puts the platform's question to it
as an `elicitation/create` request and hands the answer back. `apps_update` takes the same build options as
`cw apps update` (`tests`, `test_tags`, `hold_update`, `coverage`, `clean_database`); a clean database asks
you to type the app's name in that form — the agent cannot send it. `apps_update_base_image` is
`cw apps update-base-image`.

## In CI

```bash
export CW_URL=https://www.cloudwady.com
export CW_TOKEN=cwk_…        # from your CI secret store
cw runs --app shop --state error --json
```

`CW_TOKEN` overrides the saved token; `CW_URL` the saved platform. A change from CI needs `--yes`
(`cw backup shop --yes --wait`), and an update on a clean database the app's name
(`cw apps update shop --clean-database --confirm shop --wait`). A command the platform does not offer yet
(it runs an older version) says so. A token made before a function existed does not hold it: edit the token in
My Settings → API Tokens and tick it. Exit codes: `0` success, `1` the platform
refused or failed (or a run followed with `--wait` failed), `2` a mistake on the command line, `3` `cw attention`
found something, `4` a run followed with `--wait` was still going at `--timeout`.

`cw servers ssh` and `cw apps ssh` need cw's folder (`~/.config/cw` on Linux) kept between runs: a runner that
starts empty makes a new key each time, and each new key has to be approved.

## License

Apache License 2.0 — see [LICENSE](LICENSE). The CloudWady name and logo are not covered by it.
