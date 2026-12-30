// Package commands is the cw command line: each command, and the dispatch,
// flags, exit codes and hints around them. It uses the layers below it —
// platform, config, output, mcpbridge, selfupdate — and nothing uses it but cmd/cw.
package commands

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"time"

	"golang.org/x/term"

	"github.com/kingswady/cwcli/internal/config"
	"github.com/kingswady/cwcli/internal/output"
	"github.com/kingswady/cwcli/internal/platform"
	"github.com/kingswady/cwcli/internal/selfupdate"
	"github.com/kingswady/cwcli/internal/upload"
)

// App holds everything a command touches, so tests can swap each piece.
type App struct {
	// version is this build's (set by the release; "dev" otherwise).
	version   string
	stdin     io.Reader
	stdout    io.Writer
	stderr    io.Writer
	getenv    func(string) string
	configDir string
	// configErr says why there is no configDir: nothing is kept then, never
	// in the current directory, and commands that must keep something fail with it.
	configErr  error
	secrets    config.SecretStore
	httpClient *http.Client
	// readSecret prompts for the token without echo; nil when stdin is not a terminal.
	readSecret func(prompt string) (string, error)
	// interrupt and wait pace --follow; tests replace them.
	interrupt func() (context.Context, func())
	wait      func(ctx context.Context, d time.Duration) bool
	// stdoutIsTerminal decides whether logs are coloured by default.
	stdoutIsTerminal func() bool
	// stdinIsTerminal tells a person running cw mcp by hand from an AI client.
	stdinIsTerminal func() bool
	// stderrIsTerminal decides whether an upload's progress is one line redrawn.
	stderrIsTerminal func() bool
	// uploadClient sends cw backups import's pieces (upload.NewHTTPClient when nil).
	uploadClient *http.Client
	// executable is the file cw update replaces.
	executable func() (string, error)
	// current is the client the command used, for its token's expiry.
	current *platform.Client
	// now is swapped in tests.
	clock func() time.Time
	// flagsDefined, when set, is handed each flag set a command defines
	// (completion reads a command's flags this way).
	flagsDefined func(*flag.FlagSet)
	// sshRunner, when set, runs the ssh of cw servers ssh and cw apps ssh instead of the real one (tests).
	sshRunner func(args []string) error
	// askLine asks one question on the terminal and waits for a whole line;
	// asked is false when it did not ask. nil where cw cannot wait like that.
	askLine func(question string, wait time.Duration) (line string, asked bool)
	// openBrowser opens an address with the system's opener.
	openBrowser func(address string) error
	// keygenRunner, when set, runs instead of ssh-keygen (tests).
	keygenRunner func(args ...string) (string, error)
	// hostname is this computer's name, as an approval shows it.
	hostname func() (string, error)
}

// New is cw as the terminal runs it: this machine's config, keychain and streams.
func New(version string) *App {
	dir, dirErr := configDir()
	fallback := config.FileStore{}
	if dirErr == nil {
		fallback.Path = filepath.Join(dir, "credentials.json")
	}
	a := &App{
		version:    version,
		stdin:      os.Stdin,
		stdout:     os.Stdout,
		stderr:     os.Stderr,
		getenv:     os.Getenv,
		configDir:  dir,
		configErr:  dirErr,
		secrets:    config.KeychainStore{Fallback: fallback},
		httpClient: platform.NewHTTPClient(),
		interrupt:  signalContext,
		wait:       sleepOrDone,
		stdoutIsTerminal: func() bool {
			return term.IsTerminal(int(os.Stdout.Fd()))
		},
		stdinIsTerminal: func() bool {
			return term.IsTerminal(int(os.Stdin.Fd()))
		},
		stderrIsTerminal: func() bool {
			return term.IsTerminal(int(os.Stderr.Fd()))
		},
		uploadClient: upload.NewHTTPClient(),
		executable:   selfupdate.ExecutablePath,
		clock:        time.Now,
		askLine:      lineAsker(int(os.Stdin.Fd()), os.Stderr),
		openBrowser:  openBrowser,
		hostname:     os.Hostname,
	}
	if fd := int(os.Stdin.Fd()); term.IsTerminal(fd) {
		a.readSecret = func(prompt string) (string, error) { return readHidden(fd, a.stderr, prompt) }
	}
	return a
}

// exitInterrupted is the exit code of a command stopped by Ctrl-C (128 + SIGINT).
const exitInterrupted = 130

// readHidden reads a line from the terminal without echo. The default Ctrl-C
// would end cw with echo still off; this one restores the terminal first.
func readHidden(fd int, stderr io.Writer, prompt string) (string, error) {
	state, err := term.GetState(fd)
	if err != nil {
		return "", err
	}
	stop := onInterrupt(func() {
		_ = term.Restore(fd, state)
		fmt.Fprintln(stderr)
		os.Exit(exitInterrupted)
	})
	defer stop()
	fmt.Fprint(stderr, prompt)
	raw, err := term.ReadPassword(fd)
	fmt.Fprintln(stderr)
	return string(raw), err
}

// onInterrupt runs fn on Ctrl-C instead of the default handler, until stop.
func onInterrupt(fn func()) (stop func()) {
	signals := make(chan os.Signal, 1)
	done := make(chan struct{})
	signal.Notify(signals, os.Interrupt)
	go func() {
		select {
		case <-signals:
			fn()
		case <-done:
		}
	}()
	return func() {
		signal.Stop(signals)
		close(done)
	}
}

// configDir is cw's directory in the user's config directory ($XDG_CONFIG_HOME
// or ~/.config, ~/Library/Application Support, %AppData%), else in ~/.config —
// never a relative one, which would put the token in the current directory.
func configDir() (string, error) {
	base, err := os.UserConfigDir()
	if err == nil && filepath.IsAbs(base) {
		return filepath.Join(base, "cw"), nil
	}
	if home, homeErr := os.UserHomeDir(); homeErr == nil && filepath.IsAbs(home) {
		return filepath.Join(home, ".config", "cw"), nil
	}
	if err == nil {
		err = fmt.Errorf("%q is not an absolute path", base)
	}
	return "", fmt.Errorf("cw has nowhere private to keep its config and token (%v) — set HOME", err)
}

func (a *App) userAgent() string { return "cw/" + a.version }

func (a *App) loadConfig() config.Config { return config.Load(a.configDir) }

func (a *App) saveConfig(cfg config.Config) error {
	if a.configErr != nil {
		return a.configErr
	}
	return config.Save(a.configDir, cfg)
}

// platform is the platform to talk to and where that came from; a URL the
// user got wrong is a command-line mistake.
func (a *App) platform(explicit string) (string, string, error) {
	base, source, err := config.Resolve(explicit, a.getenv, a.configDir)
	if err != nil {
		return "", "", usagef("%v", err)
	}
	return base, source, nil
}

func (a *App) baseURL(explicit string) (string, error) {
	base, _, err := a.platform(explicit)
	return base, err
}

// normalizeURL is platform.NormalizeURL with a wrong URL as a command-line mistake.
func normalizeURL(raw string) (string, error) {
	base, err := platform.NormalizeURL(raw)
	if err != nil {
		return "", usagef("%v", err)
	}
	return base, nil
}

// client builds an authenticated client from CW_TOKEN or the saved token.
func (a *App) client() (*platform.Client, error) {
	base, err := a.baseURL("")
	if err != nil {
		return nil, err
	}
	token := a.getenv("CW_TOKEN")
	if token == "" {
		if token, err = a.secrets.Get(base); err != nil {
			return nil, fmt.Errorf("not logged in to %s — run: cw login", base)
		}
	}
	a.current = &platform.Client{Base: base, Token: token, HTTP: a.httpClient, UserAgent: a.userAgent()}
	return a.current, nil
}

// usageError is a mistake on the command line: exit code 2, not 1.
type usageError struct{ msg string }

func (e *usageError) Error() string { return e.msg }

func usagef(format string, args ...any) error {
	return &usageError{msg: fmt.Sprintf(format, args...)}
}

// Run runs one command line and returns its exit code.
func (a *App) Run(args []string) int {
	if len(args) == 0 {
		a.usage(a.stderr)
		return 2
	}
	name, rest := args[0], args[1:]
	if name == completeCommand {
		// Asked on every Tab: no hints, no network, nothing on stderr.
		return a.complete(rest)
	}
	if name == referenceCommand {
		// Run by the release to write cw-reference.json: no hints, no network.
		return a.exit(a.reference(rest))
	}
	code := a.dispatch(name, rest)
	a.afterCommand(name, code)
	return code
}

func (a *App) dispatch(name string, rest []string) int {
	switch name {
	case "help", "-h", "--help":
		a.usage(a.stdout)
		return 0
	case "version", "--version":
		fmt.Fprintln(a.stdout, "cw", a.version)
		return 0
	case "login":
		return a.exit(a.login(rest))
	case "logout":
		return a.exit(a.logout(rest))
	case "whoami":
		return a.exit(a.whoami(rest))
	case "logs":
		return a.exit(a.logs(rest))
	case "attention":
		return a.exit(a.attention(rest))
	case "mcp":
		return a.exit(a.mcp(rest))
	case "update":
		return a.exit(a.updateSelf(rest))
	case "maintenance":
		return a.exit(a.maintenance(rest))
	case "use":
		return a.exit(a.use(rest))
	case "namespaces":
		return a.exit(a.namespaces(rest))
	case "restore-points":
		return a.exit(a.restorePoints(rest))
	case "completion":
		return a.exit(a.completion(rest))
	case "backup":
		return a.exit(a.backup(rest))
	case "restart":
		return a.exit(a.restart(rest))
	case "vpn":
		return a.exit(a.vpn(rest))
	}
	if name == "runs" && len(rest) > 0 && rest[0] == "retry" {
		return a.exit(a.runsRetry(rest[1:]))
	}
	if name == "apps" && len(rest) > 0 && rest[0] == "update" {
		return a.exit(a.updateApp(rest[1:]))
	}
	if name == "apps" && len(rest) > 0 && rest[0] == "update-modules" {
		return a.exit(a.updateModules(rest[1:]))
	}
	if name == "apps" && len(rest) > 0 && rest[0] == "update-base-image" {
		return a.exit(a.updateBaseImage(rest[1:]))
	}
	if name == "apps" && len(rest) > 0 && rest[0] == "ssh" {
		return a.exit(a.appSSH(rest[1:]))
	}
	if name == "servers" && len(rest) > 0 && rest[0] == "ssh" {
		return a.exit(a.ssh(rest[1:]))
	}
	if name == "backups" && len(rest) > 0 && rest[0] == "import" {
		return a.exit(a.importBackup(rest[1:]))
	}
	if name == "backups" && len(rest) > 0 && rest[0] == "check" {
		return a.exit(a.checkBackup(rest[1:]))
	}
	if res := resourceNamed(name); res != nil {
		return a.exit(a.resource(res, rest))
	}
	fmt.Fprintf(a.stderr, "cw: unknown command %q\n\n", name)
	a.usage(a.stderr)
	return 2
}

func (a *App) exit(err error) int {
	var usage *usageError
	var refused *platform.APIError
	switch {
	case err == nil, errors.Is(err, flag.ErrHelp):
		return 0
	case errors.Is(err, errNeedsAttention):
		return exitAttention
	// --wait already said how the run ended.
	case errors.Is(err, errRunFailed):
		return 1
	case errors.Is(err, errStillRunning):
		return exitStillRunning
	case errors.Is(err, errStoppedWaiting), errors.Is(err, errUploadStopped):
		return exitInterrupted
	case errors.As(err, &usage), errors.As(err, &refused) && refused.Status == http.StatusBadRequest:
		// A 400 is the platform saying the command line was wrong (--limit 0).
		fmt.Fprintln(a.stderr, "cw:", output.Clean(err.Error()))
		return 2
	default:
		// An error may carry the platform's own message: Clean, like all it says.
		fmt.Fprintln(a.stderr, "cw:", output.Clean(err.Error()))
		return 1
	}
}

func (a *App) usage(w io.Writer) {
	fmt.Fprint(w, `cw reads your projects, apps, servers, backups and runs from the terminal — and backs up,
restarts, updates and retries them.

Usage: cw <command> [flags]

Account
  login           Save an API token (create one in My Settings → API Tokens)
  logout          Forget the saved token and delete cw's own key: the next sign-in to a server is approved anew
  whoami          Show who the token acts as, and its namespaces
  namespaces      The token's namespaces: the codes --namespace takes
  use             Switch between platforms you logged in to
  update          Update cw to the latest release (--check only looks)
  completion      Tab completion for bash, zsh or fish: source <(cw completion zsh)

Read
  attention       What needs attention now   exit code 3 when something does
  projects        List projects              cw projects show <id|name>
  apps            List apps                  cw apps show <id|name>: its URLs and repositories
  urls            List apps' URLs            with TLS and the outside-in check: --ssl expiring_soon
  servers         List servers               cw servers show <id|name>
  installers      List installed services    cw installers show <id|name>
  backups         List backups               cw backups show <id>: its off-site copies
                  …ask its server now        cw backups check <id>: done, or still running
  restore-points  An app's changes           cw restore-points <app>: commits, modules, the way back
  runs            List recent runs           cw runs show <id>
  logs            An app's logs              cw logs <app> [--since 1h] [--grep …] [--follow] [--source …]

Change (asks first; --yes from a script; the token needs the function ticked)
  backup          Back up an app now         cw backup <app> [--format dump] [--wait]
  restart         Restart an app             cw restart <app> [--wait]
  runs retry      Run a failed run again     cw runs retry <id> [--now] [--wait]
  apps update     Update an app              cw apps update <app> [--quick] [--modules …] [--wait]
                  …or some of its modules    cw apps update-modules <app> sale stock [--wait]
                  …or its base image         cw apps update-base-image <app> [--wait]: the build cw apps show offers
  maintenance     Maintenance page on / off  cw maintenance <app> on|off [--wait]
  backups import  Restore a backup file      cw backups import <file> --app <app> [--wait]
  (an update backs a production app up first: --no-backup skips it, --backup asks for it elsewhere)
  (an update's --tests, --hold, --coverage, --clean-database: that run only, not the app's settings)

Sign in
  servers ssh     A server's shell, as you   cw servers ssh <server> [-u root] [-- command]: odoo; root on request
  apps ssh        An app's shell, as you     cw apps ssh <app> [--shell]: bash in its container, or Odoo's shell

VPN (WireGuard to your servers' SSH: cw writes the file, wg-quick or the WireGuard app brings it up)
  vpn add         This computer on the VPN   cw vpn add [--namespace code]: a key made here, a file per namespace
  vpn config      Its file, as it is now     cw vpn config [--namespace code]: servers added or taken away
  vpn list        Your VPN devices           cw vpn list [--all]: * marks the ones whose key is here
  vpn remove      Take a device off the VPN  cw vpn remove <device> [--yes]

AI agents
  mcp             Serve the platform's tools to an AI client (stdio): claude mcp add -s user cloudwady -- cw mcp

Flags on every read command
  --json              Print the API response as JSON
  --namespace <code>  Only this namespace of the token
  --limit <n>         Rows per page (1-200, default 50)
  --offset <n>        Rows to skip

Names
  An app, server or installer is an id or a name. A name several share is narrowed
  with the list's filters: cw apps show v19-0 --project internal --env production
  --app (backups, runs, urls), cw logs <app> and cw restore-points <app> take --project,
  --env, --server, --version and --edition for that; they narrow only which app is meant
  (runs --state is the runs').

Environment
  CW_URL         Platform URL (default `+config.DefaultURL+`)
  CW_TOKEN       API token; overrides the saved one (for CI)
  CW_SERVER_SSH  Path of your own SSH key, linked to your servers: cw servers ssh -u root reads it
                 when the platform does not answer (CW_SERVER_SSH_<server id>: one server's key)

Run "cw <command> --help" for a command's own flags.
`)
}

// newFlags is a flag set that reports to stderr and returns errors instead of exiting.
func (a *App) newFlags(name string) *flag.FlagSet {
	fs := flag.NewFlagSet("cw "+name, flag.ContinueOnError)
	fs.SetOutput(a.stderr)
	if a.flagsDefined != nil {
		a.flagsDefined(fs)
	}
	return fs
}

// parseArgs lets flags follow positional arguments ("cw apps show shop --json"),
// which the flag package alone stops at.
func parseArgs(fs *flag.FlagSet, args []string) ([]string, error) {
	var positional []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		args = fs.Args()
		if len(args) == 0 {
			return positional, nil
		}
		positional = append(positional, args[0])
		args = args[1:]
	}
}

// useColor decides --color: auto colours a terminal unless NO_COLOR is set
// (https://no-color.org); JSON is never coloured.
func (a *App) useColor(mode string, asJSON bool) (bool, error) {
	switch mode {
	case "always":
		return !asJSON, nil
	case "never":
		return false, nil
	case "auto":
		return !asJSON && a.getenv("NO_COLOR") == "" && a.stdoutIsTerminal(), nil
	}
	return false, usagef("--color is auto, always or never, not %q", mode)
}

// signalContext ends on Ctrl-C.
func signalContext() (context.Context, func()) {
	return signal.NotifyContext(context.Background(), os.Interrupt)
}

// sleepOrDone waits d; false when ctx ended first.
func sleepOrDone(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
