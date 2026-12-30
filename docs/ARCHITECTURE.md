# Architecture

`cw` is one binary (`cmd/cw`) over layered packages in `internal/`. Code only calls **downward**:
`cmd/cw/layers_test.go` fails the build's tests when an import breaks that.

```
cmd/cw                    entry point: builds commands.App with the version, runs it, exits
└── internal/commands     the command line: dispatch, flags, exit codes, hints — and each command
    ├── mcpbridge         cw mcp: stdio ↔ <platform>/mcp, one JSON-RPC message per line
    ├── selfupdate        cw update: the latest release, its signed checksums.txt checked, swapped in atomically
    ├── upload            cw backups import: a file in pieces to a server's DownloaderWady, from where its copy ends
    ├── config            the platforms logged in to, the one in use, one token each (keychain or 0600 file)
    ├── output            tables aligned by visible width, colours, JSON, times
    └── platform          the /api/v1 client, and the rule for where a token may be sent
```

| Package      | Owns                                                                                     | May import                          |
| ------------ | ---------------------------------------------------------------------------------------- | ----------------------------------- |
| `commands`   | every command (`account`, `resources` + `details`, `restorepoints`, `logs`, `ssh` + `computer` + `linked` + `question_*` + `appshell`, `attention`, `writes` + `updates` + `build` + `baseimage` + `imports`, `vpn`, `completion`, `update`, `mcp`) and `cli.go` | all of the below |
| `mcpbridge`  | `Bridge`: forwards an AI client's messages with the MCP headers the platform checks; runs a change's confirmation for a 2025 client (`confirm.go`) | — |
| `selfupdate` | `LatestTag`, `Fetch`, `ReplaceExecutable`, `Newer`                                         | `platform`                          |
| `upload`     | `Target.Status`/`Put`/`Cancel` (no token: the URL's signature is the credential), `Refused`, `NetworkError`, `CheckURL` (https only off this machine), `NewHTTPClient` (no total timeout; a stalled write fails) | `platform` |
| `config`     | `Config`, `Resolve` (flag → `CW_URL` → saved → default), `SecretStore`                     | `platform`                          |
| `output`     | `Clean`, `Text`, `LogLine`, `Table`, `WriteTable`, `Colorize`, `Style`, `Ago`, `LocalTime` | —                                   |
| `platform`   | `Client.Get`/`GetContext`, `APIError`, `NoAnswer` (silent, or a refusal), `NormalizeURL` (never plain http off this machine), no redirects | —                     |

## Where things go

- **A read command over an API function** — a `resource` entry in `commands/resources.go` (list, `show`,
  filters, columns). Anything else gets its own file in `commands/`. Commands reach the platform only through
  `platform.Client`.
- **What a detail view shows beyond its fields** (an app's URLs and repositories, a backup's off-site copies, a
  project's environments) — the resource's `extra`, in `commands/details.go`. A value computed from the whole
  record (a run that is `retrying`, a URL's check with its reason) is a field's `derive`; a field marked
  `hideEmpty` leaves its column out of a table no row fills, and its row out of a detail view — how a newer
  field stays out of sight against an older platform. A resource the API has no single read for is `noShow`.
- **A command the platform may not have yet** — wrap its error in `notOffered`: an older platform's "No API
  function at …" becomes "does not offer cw … yet".
- **Tab completion** — `commands/completion.go`. The scripts ask `cw __complete <words>`, which reads a
  command's flags by running it with `-h` on a quiet copy of the app (`flagsDefined`): a command must define
  its flags before it does anything else. Fixed flag values live in `flagValues`. It never calls the platform.
- **The CLI reference** — `commands/reference.go`. `cw __reference --json` (hidden) lists every command the
  help lists, with its usage, description, flags (the same flag sets completion reads) and examples; the release
  writes it to `cw-reference.json`, publishes it beside the archives and lists it in the signed `checksums.txt`.
  The platform's `/docs/reference/cli` renders it.
- **A command that changes something** — `commands/writes.go`: `confirm` (y/N, a change to a production app by its name,
  `--yes` without a terminal), `postWrite` (one `Idempotency-Key` per command, reused on its own retries of a
  429 or a lost connection: `platform.NetworkError`), `writeError` (a refusal's code and `reason` in words) and
  `waitRun` (`--wait`: the run polled until it ends; exit 1 failed, 4 still going, 130 Ctrl-C).
  `waitAfterBackup` follows the run that goes first (`backup_run_id`: a backup, or an import), then the change,
  on one `--timeout`; its words (`firstRun`) name which. `reportWrite` is the second half of `runWrite`, for a
  command that sends its change itself.
- **`cw backups import`** — `commands/imports.go`. `apps.upload` signs an upload; `upload.Target` sends the file
  to the app's server's DownloaderWady in `piece_size` pieces read from disk (`io.SectionReader`), each from
  where the server's copy ends (GET, or a 409's offset), a piece cut off sent again after a pause
  (`pieceAttempts`). Progress is one redrawn stderr line in a terminal (`meter`), a line per tenth elsewhere.
  Ctrl-C or a failure DELETEs the upload (exit 130 / 1). Then `apps.import` through `postWrite`; its answer is
  a write's, the import run as `backup_run_id`, followed with `importFirst`. `commands/updates.go` holds `cw maintenance`, `cw apps update` and `cw apps update-modules`
  (subcommands of `apps`, as `runs retry` is of `runs`). `cw update` stays cw's own update and nothing else:
  `updateSelf` answers an app named there, or a flag only an app's update takes, with where that went
  (`namesSomething` skips the values of `updateValueFlags`; a test keeps that list whole).
- **An update's build options** — `commands/build.go`. `buildFlags` are pairs (`--tests` / `--no-tests`,
  `--hold` / `--no-hold`, a `toggle` each; with neither, nothing is sent and the app's own setting holds),
  `--test-tags` (refused empty: the platform reads that as not given, the app's own tags) and `--confirm`.
  `check` refuses what no app makes right before the lookup, `checkFor` what production never runs once the
  app's environment is known (a hold there too: the platform takes it and holds nothing). There is no base
  image flag: an update builds on the one the app records, and nothing sends `pull_base_image`. A clean
  database is never sent without `confirm_name`: `typeName` asks for the app's name in a terminal, even with
  `--yes`, or takes `--confirm`; the name typed is the answer, so the change is not asked again. A platform
  from before build options answers `unknown_parameter`, which `buildOptionsRefused` says as such, naming
  only the flags whose parameters it refused (`--hold` alone on one from before the hold). `cw mcp`
  needs nothing of its own: `apps_update` is the platform's tool, and its typed name is a field of the
  platform's confirmation form.
- **The base image** — `commands/baseimage.go`. `cw apps update-base-image` reads apps.get's `base_image`
  first: no block is a platform without the move, no `offer` is said from `refusal` / `waits_for`
  (`baseImageWhy`) without posting. Otherwise it asks with the build the app runs → the offer (12-hex short
  form, `shortDigest`) and posts `build` = the offer, so the platform refuses a target that moved since
  (`base_image_held`, reason `changed`; `baseImageHeld` turns each reason into what to do, in `writeError`).
  `--build` (a prefix of 12 hex or more) must match the offer, then the offer is sent in full. The same block
  gives `cw apps show` its four base image rows (derived fields in `resources.go`, left out when absent).
- **A change through `cw mcp`** — `mcpbridge/confirm.go`. The platform offers a change only to a 2026-07-28
  request that declares form elicitation, and answers it `input_required` (a form and a signed `requestState`).
  A 2026-07-28 client runs that itself and passes through untouched. For a 2025 client whose `initialize`
  declared `elicitation` (empty, or with `form`), the bridge sends `tools/list` and `tools/call` the 2026-07-28
  way, puts each form to the client as an `elicitation/create` request (answers routed by id while the read
  loop keeps serving), retries with the answer, and drops any `inputResponses` / `requestState` a request
  brought itself: only the form confirms. At most `maxRounds` questions, each waiting `confirmWait`.
- **A sign-in** — `commands/ssh.go`: `certificate` (kept, or asked for through `postWriteWithin`) for `cw servers
  ssh` and `cw apps ssh` (`appshell.go`), always for cw's own key. `commands/computer.go` makes that key with
  `ssh-keygen`, one per platform (`ssh/cw-key-<host>`), aside and then put in place, and reads its public half
  from the private one each time, so a key cut off is made anew. A 403 `access_denied` asks `/whoami`: a key not
  among its `computers.approved` is an unapproved computer (`approveComputer`: the page with `cw_key` and
  `cw_name`, then `/whoami` every 2 s), else the refusal stands. `commands/linked.go` is `cw servers ssh` without
  the platform: `platform.NoAnswer` alone decides that it is silent (a refusal in the API's JSON never is, its own
  `internal_error` is), known after
  `signInPatience`; then a kept certificate signs in, or as root the person's linked key, the host key always
  checked (`linkedArgs`). `usableLink` is the only place a key of the person's is read: never while the platform
  answers. `ssh/linked-servers.json` holds the platform's last `linked_servers` per platform and key
  (and per token, by a mark of it: an answer names the servers of its token's namespaces only),
  `ssh/link-answers.json` what was asked. The question waits in `question_unix.go`, with poll and in the
  terminal's own mode: nothing typed for ssh is read, and nothing is asked where that cannot be done.
- **The VPN** — `commands/vpn.go`. `cw vpn add` asks `/whoami` for the namespace (named, or the token's only
  one) and its `vpn_file`, the file's name, taken only when it is a WireGuard interface name (`fileTunnel`); a key
  already there is refused without `--force` (`keptAlready`). It makes the X25519 pair with `crypto/ecdh`
  (clamped, as `wg genkey` does), posts only its public half (`vpn.devices.add`, through `postWrite`), and writes
  `vpn/<host>/<tunnel>.key` and `.conf` through `config.WritePrivate` once the answer's `filename` is the one whoami
  gave. `<host>` is the platform's (`hostFileName`, as cw's own SSH key is named), so a copy of a platform, whose
  namespaces have the same codes, keeps its keys apart. `withPrivateKey` puts `PrivateKey = …` right after the first
  `[Interface]` and refuses a file that sets a key, or a command wg-quick runs as root (PreUp, PostUp, PreDown,
  PostDown). Which key kept here is which namespace's is the platform's answer: the device of `vpn.devices` whose
  `public_key` is one of them (`localKeys`, `deviceHere`); cw keeps no list of its own. A token without one of the
  four functions is told all four (`vpnRefusal`). `vpn` is a group with no command of its own: `firstWords` offers
  it to Tab.
- **A name lookup** — `resolveID` in `commands/resources.go`, the one place a name becomes an id. It asks the
  list with the lookup's `scope` (namespace, `--all`, the filters given) and, where the resource has a
  `nameSearch` parameter (apps: `search`), only for the names containing it; it keeps the exact matches, any
  case. A filter with a `narrows` text is also offered by the commands that name such a record (`--app`,
  `cw logs <app>`) — give it one only where the flag cannot collide with that command's own filters.
- **A column** — the resource's column list; its colour, keyed by the API field, in `output/color.go`.
- **Anything printed** goes through `output`; **anything kept on the machine** through `config`, whose
  `WritePrivateJSON` writes a synced 0600 temp file and renames it into cw's 0700 directory — never a relative
  path: without a config directory cw keeps nothing rather than use the current one.

## Conventions

- **Exit codes:** `0` success, `1` the platform refused or failed (or a followed run failed), `2` a mistake on
  the command line (`usagef`, or an HTTP 400), `3` `cw attention` found something, `4` `--wait` gave up on a run
  still going, `130` Ctrl-C.
- **A token goes only where the user sent it:** https (or this machine), no redirects, never on the command line.
- **Colour only in a terminal**, unless `--color always`; `NO_COLOR` is honoured; JSON is never coloured.
- **What the platform says is `output.Clean` before it is printed** — no control characters but tab and
  newline; `Text` (every cell), `LogLine` and error output do it, and cw's own colours come after.
- **Tests sit beside the code.** Command tests run the real command line against a fake API (`newHarness`,
  `fakeAPI` in `commands/cli_test.go`); lower layers are tested directly.
- **Release:** push a tag `vX.Y.Z`. GoReleaser builds `./cmd/cw` and stamps `-X main.version`; `cw update`
  and the install scripts rely on the version-less archive names in `.goreleaser.yaml`. It also signs
  `checksums.txt` (`scripts/sign.sh`, OpenSSL ed25519, a raw 64-byte `checksums.txt.sig`) and writes the
  Homebrew cask into `kingswady/homebrew-tap`. Two repository secrets: `CW_SIGNING_KEY` (the release key's
  PEM) and `HOMEBREW_TAP_DEPLOY_KEY` (a write deploy key of the tap).
- **The release key:** its public half is `releaseKeys` in `internal/selfupdate`; `cw update` refuses a release
  that is not signed by one of them, so a release without the secret cannot be installed by any cw from 0.9.0
  on. To rotate: release once signed with the old key and listing both public keys, then switch the secret
  and drop the old key in a later release. Losing the private key means a new one ships in a release people
  install by hand (the install scripts), since no cw would accept it through `cw update`.
- **The release lookup** reads where `releases/latest` points without following redirects; a repository that
  moved points to its new `releases/latest` first, which is followed (https only, a few times at most). cw 0.7.0
  and older did not, and cannot update past the rename to `kingswady/cwcli` by themselves.
