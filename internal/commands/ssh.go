package commands

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/kingswady/cwcli/internal/config"
	"github.com/kingswady/cwcli/internal/output"
	"github.com/kingswady/cwcli/internal/platform"
)

// cw servers ssh signs in to a server with a certificate the platform signs for
// cw's own key (computer.go): as odoo by default (the login appshell,
// forced into the dashboard's server shell), as root with -u root. It lasts the
// server's setting, is kept per server and account beside the server's pinned
// host key in cw's own folder, and is asked for again once it runs out. The
// platform's side, in deployment_workflow: docs/specs/ssh-certificates.md and
// docs/specs/ssh-odoo-default-root-owners.md.

// certificateMargin is how long a kept certificate must still be valid to be used again.
const certificateMargin = time.Minute

// signInPatience is how long cw servers ssh waits for a silent platform before
// it signs in without it; tests shorten it.
var signInPatience = 15 * time.Second

// sshFailed is ssh's own exit status: it could not sign in, or the connection broke.
const sshFailed = 255

// keyVariable names the person's own key, linked to a server, for when the
// platform does not answer and --key is not given: keyVariable_<server id> for
// one server, else keyVariable for every server. cw never looks for a key.
const keyVariable = "CW_SERVER_SSH"

// The accounts -u asks for: odoo, the default, opens the server's shell only;
// root takes an operator or an Admin of the namespace owning the server's cloud provider.
const (
	odooAccount = "odoo"
	rootAccount = "root"
)

// accessHints say what a certificate for each account takes: the platform's
// 403 does not.
var accessHints = map[string]string{
	odooAccount: "the odoo shell takes terminal access to the server",
	rootAccount: "root on a server is for operators and the Admins of the namespace that owns its cloud provider account",
}

// sshCertificate is the platform's answer, and what cw keeps of it.
type sshCertificate struct {
	Certificate string      `json:"certificate"`
	Serial      json.Number `json:"serial"`
	ValidBefore string      `json:"valid_before"`
	Host        string      `json:"host"`
	Port        json.Number `json:"port"`
	// User is the login ssh signs in to (appshell, root); Account is what it
	// opens: odoo or root from cw servers ssh, app from cw apps ssh.
	User       string   `json:"user"`
	Account    string   `json:"account"`
	KnownHosts []string `json:"known_hosts"`
	// Mode is the app shell's (shell or odoo); App and Server name the app and its server.
	Mode   string    `json:"mode,omitempty"`
	App    string    `json:"app,omitempty"`
	Server recordRef `json:"server,omitempty"`
	// PublicKey is the key it was signed for: another platform's, or one made anew, asks again.
	PublicKey string `json:"public_key,omitempty"`
	// Link and LinkedServers are about the person's own keys, not the
	// certificate (linked.go): not kept with it. nil from a platform before linked keys.
	Link          *linkOffer      `json:"link,omitempty"`
	LinkedServers *[]linkedServer `json:"linked_servers,omitempty"`
	// Failed: ssh failed with it once. A new one is asked for; it is used again
	// only where there is no other way in.
	Failed bool `json:"failed,omitempty"`
	// reused: it came from cw's folder, not from the platform just now.
	reused bool
}

// sshServer is what cw servers ssh signs in to: the server's id, the server as typed, and the account.
type sshServer struct{ id, typed, account, reason string }

// body is what cw servers ssh asks for besides the key; a reason only when
// given, since a platform from before reasons refuses the parameter.
func (s sshServer) body() map[string]any {
	body := map[string]any{"user": s.account}
	if s.reason != "" {
		body["reason"] = s.reason
	}
	return body
}

// kept names the files cw keeps for this server and account.
func (s sshServer) kept() string { return s.id + "-" + s.account }

// keptPath is a file cw keeps for one certificate, kept naming it ("41-odoo",
// "app-12-shell"): suffix "-cert.pub", "-known_hosts" or ".json", "" for cw's
// key under that name (putKeyBeside).
func keptPath(dir, kept, suffix string) string {
	return filepath.Join(dir, kept+suffix)
}

// certificateRequest is one certificate cw asks the platform for: cw servers ssh's for
// a server and account, cw apps ssh's for an app and mode.
type certificateRequest struct {
	command string         // "cw servers ssh", as a refusal names it
	kept    string         // the name of the files cw keeps it in
	path    string         // where it is asked for
	body    map[string]any // what is asked besides the public key
	hint    string         // the line a 403 access_denied adds: what the certificate takes
	// fresh asks the platform whatever cw keeps: a root sign-in with a reason,
	// which only a new certificate carries to the server's owners.
	fresh bool
	// patience is how long cw waits for a silent platform; 0 as for any change.
	patience time.Duration
	// signed refuses an answer that is not what was asked (an older platform
	// signs something else) and says what it opens: "for odoo on web-1".
	signed func(sshCertificate) (string, error)
}

func (a *App) ssh(args []string) error {
	fs := a.newFlags("servers ssh")
	account := fs.String("u", odooAccount, "the account: odoo (the server's shell) or root")
	keyPath := fs.String("key", "", "your own key linked to the server, for when the platform does not answer "+
		"(default: $"+keyVariable+"_<server id>, else $"+keyVariable+")")
	namespace := fs.String("namespace", "", "look the server up in this namespace only")
	reason := fs.String("reason", "", "with -u root: why, quoted in the notice the server's owners read")
	fs.Usage = func() {
		fmt.Fprint(a.stderr, "Usage: cw servers ssh <server> [-u odoo|root] [--reason text] [--key path] [--namespace code] [-- command]\n\n"+
			"Opens the server's shell as odoo from this machine (the dashboard's server shell), with a\n"+
			"certificate the platform signs for this computer; it takes terminal access to the server.\n"+
			"-u root signs in to root instead, which takes an operator or an Admin of the namespace that owns\n"+
			"the server's cloud provider. A command after -- needs -u root: the odoo shell opens a shell only.\n"+
			"A root certificate is mailed to the server's owners (to the operators for staff); --reason\n"+
			"says why in that mail, and asks for a new certificate so that the mail goes out.\n\n"+
			"cw signs in with a key of its own, made on this computer. The first time, cw opens a page in the\n"+
			"browser and waits: approve this computer there when the page shows the code cw prints. My\n"+
			"Settings → SSH Keys lists your computers. The ssh it starts follows your ~/.ssh/config, but signs\n"+
			"in with the certificate only, not with a key you named there.\n\n"+
			"The certificate lasts as long as the server's setting says (15 minutes by default); cw keeps it\n"+
			"per server and account and asks again once it runs out, or once ssh failed with it (revoked).\n"+
			"The token needs whoami and servers.ssh_certificate ticked; the server's sign-in log names you.\n\n"+
			"When the platform does not answer, cw signs in with the certificate it kept while that is valid,\n"+
			"else, with -u root only, with your own key where you linked it to the server (My Settings → SSH\n"+
			"Keys). Only then does cw read it: the one --key names, else the path in "+keyVariable+"_<server id>\n"+
			"(the id cw servers lists, as in "+keyVariable+"_srv_7k2m9xq4pzta, or in capitals), else the path\n"+
			"in "+keyVariable+". A key without its .pub has its public key read by ssh-keygen -y (an encrypted\n"+
			"key asks for its passphrase). cw learns which servers hold a key of yours each time it asks for a\n"+
			"new certificate, and offers once to link one to a server that has none. It then finds a linked\n"+
			"server by its id or name, any other by its id. When the platform refuses, cw stops.\n\nFlags:\n")
		fs.PrintDefaults()
	}
	own, command := splitCommand(args)
	positional, err := parseArgs(fs, own)
	if err != nil {
		return err
	}
	if *account != odooAccount && *account != rootAccount {
		return usagef("-u is odoo or root, not %q", *account)
	}
	if len(positional) != 1 {
		fs.Usage()
		return usagef("name one server: cw servers ssh <id|name>")
	}
	if len(command) > 0 && *account != rootAccount {
		return usagef("a command runs as root: add -u root (the odoo shell opens a shell only)")
	}
	if *reason != "" && *account != rootAccount {
		return usagef("--reason goes with -u root: only a root certificate is told to anyone")
	}
	c, err := a.client()
	if err != nil {
		return err
	}
	quick := *c.HTTP
	quick.Timeout = signInPatience
	c.HTTP = &quick
	dir, err := a.sshDir()
	if err != nil {
		return err
	}
	id, silence, err := a.serverID(c, dir, positional[0], *namespace)
	if err != nil {
		return err
	}
	server := sshServer{id: id, typed: positional[0], account: *account, reason: strings.TrimSpace(*reason)}
	login := sshLogin{dir: dir, command: command}
	if silence != nil {
		return a.signInUnanswered(c, server, login, *keyPath, silence)
	}
	if login.key, err = a.ownKey(c.Base, dir); err != nil {
		return err
	}
	certificate, err := a.serverCertificate(c, server, login)
	if _, silent := platform.NoAnswer(err); silent {
		return a.signInUnanswered(c, server, login, *keyPath, err)
	}
	if err != nil {
		return err
	}
	if *keyPath != "" {
		fmt.Fprintf(a.stderr, "cw: --key was not needed: it names your linked key, for when %s does not answer\n", hostOf(c.Base))
	}
	a.keepLinked(c, login, certificate.LinkedServers)
	if a.offerLink(c, server, login, certificate.Link) {
		// The next sign-in to either account, also one made during this, asks
		// anew: the answer is how cw learns of the link.
		for _, account := range []string{odooAccount, rootAccount} {
			_ = os.Remove(keptPath(dir, sshServer{id: id, account: account}.kept(), ".json"))
		}
	}
	return a.signInCertified(server, login, certificate)
}

// sshLogin is what cw signs in with: the key, cw's folder for what it keeps,
// and the command ssh is given.
type sshLogin struct {
	key     sshKey
	dir     string
	command []string
}

// signInCertified signs in with certificate, kept for server.
func (a *App) signInCertified(server sshServer, login sshLogin, certificate sshCertificate) error {
	if err := checkTarget(certificate.User, certificate.Host, certificate.Port); err != nil {
		return err
	}
	return a.signIn(login, server.kept(), certificate)
}

// splitCommand parts cw's own arguments from the command after "--", which is ssh's.
func splitCommand(args []string) (own, command []string) {
	for i, arg := range args {
		if arg == "--" {
			return args[:i], args[i+1:]
		}
	}
	return args, nil
}

// namedKey is the person's own key at path, its public line from the .pub
// beside it or from ssh-keygen; from is what named it.
func (a *App) namedKey(path, from string) (sshKey, error) {
	key := sshKey{path: a.expandHome(path)}
	var err error
	if key.public, err = a.publicKey(key.path); err != nil {
		return sshKey{}, fmt.Errorf("%s: %w", from, err)
	}
	return key, nil
}

// keyPath is the linked key's path and what named it: --key, else the server's own
// variable (its id as cw lists it, or in capitals), else the one for every server.
func (a *App) keyPath(flagPath, id string) (path, from string) {
	if flagPath != "" {
		return flagPath, "--key"
	}
	for _, name := range []string{keyVariable + "_" + id, keyVariable + "_" + strings.ToUpper(id), keyVariable} {
		if value := a.getenv(name); value != "" {
			return value, name
		}
	}
	return "", ""
}

// publicKey is key's public line: its .pub, else what ssh-keygen -y reads from
// the private key. cw never parses a private key itself.
func (a *App) publicKey(key string) (string, error) {
	line, readErr := os.ReadFile(key + ".pub")
	if readErr == nil {
		return strings.TrimSpace(string(line)), nil
	}
	derived, deriveErr := a.deriveKey(key)
	if deriveErr != nil {
		return "", fmt.Errorf("no public key for %s: no %s.pub (%v), and ssh-keygen -y could not read the key (%v)",
			key, filepath.Base(key), readErr, deriveErr)
	}
	fmt.Fprintf(a.stderr, "cw: no %s.pub, so its public key came from ssh-keygen -y\n", filepath.Base(key))
	return derived, nil
}

// deriveKey runs ssh-keygen -y on key in this terminal, so an encrypted key asks
// for its passphrase.
func (a *App) deriveKey(key string) (string, error) {
	out, err := a.keygen(true, "-y", "-f", key)
	if err != nil {
		return "", err
	}
	line := strings.TrimSpace(out)
	if len(strings.Fields(line)) < 2 {
		return "", errors.New("ssh-keygen printed no public key")
	}
	return line, nil
}

func (a *App) expandHome(path string) string {
	if rest, ok := strings.CutPrefix(path, "~/"); ok {
		return filepath.Join(a.getenv("HOME"), rest)
	}
	return path
}

// sshDir is where cw keeps certificates and host keys: its own folder, 0700.
func (a *App) sshDir() (string, error) {
	if a.configErr != nil {
		return "", fmt.Errorf("nowhere to keep the certificate: %w", a.configErr)
	}
	dir := filepath.Join(a.configDir, "ssh")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	return dir, os.Chmod(dir, 0o700)
}

// serverCertificate is cw servers ssh's certificate for the server and account.
func (a *App) serverCertificate(c *platform.Client, server sshServer, login sshLogin) (sshCertificate, error) {
	return a.certificate(c, certificateRequest{
		command:  "cw servers ssh",
		kept:     server.kept(),
		path:     "/servers/" + server.id + "/ssh-certificate",
		body:     server.body(),
		hint:     accessHints[server.account],
		fresh:    server.reason != "",
		patience: signInPatience,
		signed: func(fresh sshCertificate) (string, error) {
			// A platform from before accounts takes no user and signs root.
			if signed := cmp.Or(fresh.Account, rootAccount); signed != server.account {
				return "", fmt.Errorf("%s signed a certificate for %s, not %s — it needs a newer platform version; cw did not sign in",
					c.Base, signed, server.account)
			}
			return "for " + server.account + " on " + server.typed, nil
		},
	}, login)
}

// certificate is the kept certificate while it holds for this key, else a new
// one from the platform, kept once it is what was asked.
func (a *App) certificate(c *platform.Client, req certificateRequest, login sshLogin) (sshCertificate, error) {
	dir, public := login.dir, login.key.public
	if !req.fresh {
		if kept, ok := a.keptCertificate(dir, req.kept, public); ok && !kept.Failed {
			return kept, nil
		}
	}
	raw, err := a.askCertificate(c, req, public)
	if err != nil {
		return sshCertificate{}, err
	}
	var fresh sshCertificate
	if err := platform.Decode(raw, &fresh); err != nil {
		return sshCertificate{}, err
	}
	what, err := req.signed(fresh)
	if err != nil {
		return sshCertificate{}, err
	}
	fresh.PublicKey = public
	fmt.Fprintf(a.stderr, "cw: certificate %s %s, valid until %s UTC\n", fresh.Serial, what, output.Clean(fresh.ValidBefore))
	files := map[string]string{
		keptPath(dir, req.kept, "-cert.pub"):    fresh.Certificate + "\n",
		keptPath(dir, req.kept, "-known_hosts"): strings.Join(fresh.KnownHosts, "\n") + "\n",
	}
	for path, content := range files {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			return sshCertificate{}, err
		}
	}
	kept := fresh
	kept.Link, kept.LinkedServers = nil, nil
	meta, err := json.Marshal(kept)
	if err != nil {
		return sshCertificate{}, err
	}
	return fresh, os.WriteFile(keptPath(dir, req.kept, ".json"), meta, 0o600)
}

// askCertificate asks the platform for the certificate, and again once the
// person approved this computer.
func (a *App) askCertificate(c *platform.Client, req certificateRequest, public string) (json.RawMessage, error) {
	body := map[string]any{"public_key": public}
	maps.Copy(body, req.body)
	raw, _, err := a.postWriteWithin(c, req.path, body, req.patience)
	if accessDenied(err) {
		if err := a.approveComputer(c, public, certificateError(c, req, err)); err != nil {
			return nil, err
		}
		raw, _, err = a.postWriteWithin(c, req.path, body, req.patience)
	}
	if err != nil {
		return nil, certificateError(c, req, err)
	}
	return raw, nil
}

// keptCertificate is the certificate kept under that name while it holds for this key.
func (a *App) keptCertificate(dir, name, public string) (kept sshCertificate, ok bool) {
	raw, err := os.ReadFile(keptPath(dir, name, ".json"))
	if err != nil || json.Unmarshal(raw, &kept) != nil || !sameKey(kept.PublicKey, public) ||
		!a.clock().Add(certificateMargin).Before(validUntil(kept.ValidBefore)) {
		return sshCertificate{}, false
	}
	kept.reused = true
	return kept, true
}

// certificateError is a refused certificate, said as cw says a refused change,
// except that a 403 access_denied gets the request's hint on a line of its own
// (a 400 says its reason itself: Harden Server sets the server up).
func certificateError(c *platform.Client, req certificateRequest, err error) error {
	if accessDenied(err) {
		return fmt.Errorf("%w\n%s", err, req.hint)
	}
	return writeError(c, req.command, err)
}

func accessDenied(err error) bool {
	var refused *platform.APIError
	return errors.As(err, &refused) && refused.Status == http.StatusForbidden && refused.Code == "access_denied"
}

func sameKey(a, b string) bool {
	left, right := strings.Fields(a), strings.Fields(b)
	return len(left) >= 2 && len(right) >= 2 && left[0] == right[0] && left[1] == right[1]
}

// validUntil reads the platform's UTC time ("2006-01-02 15:04:05"); zero when unreadable.
func validUntil(value string) time.Time {
	for _, layout := range []string{"2006-01-02 15:04:05", time.RFC3339} {
		if at, err := time.ParseInLocation(layout, value, time.UTC); err == nil {
			return at
		}
	}
	return time.Time{}
}

// sshArgs is ssh's command line: cw's key with its certificate beside it (kept
// names both), the platform's pin of the host key. ssh signs in with that
// certificate or not at all: it follows ~/.ssh/config, and would else go on with
// a key named there once the server refused it. PubkeyAcceptedKeyTypes is the
// name every OpenSSH takes, and holds only for a certificate ssh finds beside
// the key: with CertificateFile it drops cw's key as well, and nothing signs.
func sshArgs(login sshLogin, kept string, certificate sshCertificate) []string {
	checking := "StrictHostKeyChecking=yes"
	if len(certificate.KnownHosts) == 0 {
		// The platform has no pin yet: the first sign-in pins it in cw's own file.
		checking = "StrictHostKeyChecking=accept-new"
	}
	args := []string{
		"-i", keptPath(login.dir, kept, ""),
		"-o", "IdentitiesOnly=yes",
		"-o", "PubkeyAcceptedKeyTypes=ssh-ed25519-cert-v01@openssh.com",
		"-o", "UserKnownHostsFile=" + optionPath(keptPath(login.dir, kept, "-known_hosts")),
		"-o", checking,
	}
	return append(args, sshTarget(certificate.User, certificate.Host, certificate.Port, login.command)...)
}

// sshTarget ends ssh's command line: the port unless it is 22, the login at the host, the command.
func sshTarget(user, host string, port json.Number, command []string) []string {
	var args []string
	if port := port.String(); port != "" && port != "22" {
		args = append(args, "-p", port)
	}
	return append(append(args, user+"@"+host), command...)
}

// What ssh takes for a login and a host: nothing it could read as an option.
var (
	sshUserName = regexp.MustCompile(`^[a-z_][a-z0-9_-]*$`)
	sshHostName = regexp.MustCompile(`^[0-9A-Za-z:][0-9A-Za-z._:-]*$`)
)

// checkTarget refuses a login, host or port that is none.
func checkTarget(user, host string, port json.Number) error {
	number, err := strconv.Atoi(cmp.Or(port.String(), "22"))
	if err != nil || number < 1 || number > 65535 || !sshUserName.MatchString(user) || !sshHostName.MatchString(host) {
		return fmt.Errorf("cw does not sign in to %q on port %s", user+"@"+host, port)
	}
	return nil
}

// optionPath quotes a path for an -o value: ssh ends the value at a space, and
// cw's folder on macOS is under "Application Support".
func optionPath(path string) string {
	return `"` + path + `"`
}

// signIn runs ssh with certificate, kept under kept; options come before the
// rest of its command line. When ssh itself fails with a certificate kept from
// an earlier sign-in, cw lets it go: a revoked one is refused until it runs
// out, and ssh says only "Permission denied", so the next run asks for a new
// one. ssh fails the same way when the connection breaks, so cw never signs in
// again on its own.
func (a *App) signIn(login sshLogin, kept string, certificate sshCertificate, options ...string) error {
	if err := putKeyBeside(login, kept); err != nil {
		return fmt.Errorf("putting cw's key beside its certificate: %w", err)
	}
	err := a.runSSH(append(options, sshArgs(login, kept, certificate)...))
	var exit interface{ ExitCode() int }
	if certificate.reused && errors.As(err, &exit) && exit.ExitCode() == sshFailed && markFailed(login.dir, kept, certificate) {
		fmt.Fprintf(a.stderr, "cw: ssh failed with certificate %s, kept from an earlier sign-in (revoked, or the "+
			"connection broke); cw let it go: run the command again for a new one\n", certificate.Serial)
	}
	return err
}

// putKeyBeside has cw's key under the name its certificate is kept by, where
// ssh looks for the two together: a link to it, or a copy where the disk has none.
func putKeyBeside(login sshLogin, kept string) error {
	path := keptPath(login.dir, kept, "")
	key, err := os.ReadFile(login.key.path)
	if err != nil {
		return err
	}
	if beside, err := os.ReadFile(path); err == nil && bytes.Equal(beside, key) {
		return os.Chmod(path, 0o600)
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if os.Link(login.key.path, path) == nil {
		return nil
	}
	return config.WritePrivate(path, key)
}

// markFailed marks the kept certificate as one ssh failed with, unless it was
// marked before or another cw put a new one in its place.
func markFailed(dir, kept string, certificate sshCertificate) bool {
	path := keptPath(dir, kept, ".json")
	var now sshCertificate
	raw, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(raw, &now) != nil || now.Serial != certificate.Serial || now.Failed {
		return false
	}
	now.Failed = true
	return config.WritePrivateJSON(path, now) == nil
}

// runSSH runs ssh in this terminal; tests replace it.
func (a *App) runSSH(args []string) error {
	if a.sshRunner != nil {
		return a.sshRunner(args)
	}
	cmd := exec.Command("ssh", args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}
