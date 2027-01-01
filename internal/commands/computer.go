package commands

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/kingswady/cwcli/internal/config"
	"github.com/kingswady/cwcli/internal/platform"
)

// cw signs in with a key of its own, made on this computer, one per platform:
// the platform signs a short certificate for it, and no server knows the key
// itself. Its owner approves the computer once, in the browser, with the
// password: a token alone never can. The platform's side, in
// deployment_workflow: docs/specs/cw-computers.md.

const (
	approvalPoll = 2 * time.Second
	approvalWait = 5 * time.Minute
)

// sshKey is a private key's file and its public line.
type sshKey struct{ path, public string }

var notInAFileName = regexp.MustCompile(`[^a-z0-9.-]`)

// ownKeyPath is where cw keeps its key for the platform at base.
func ownKeyPath(dir, base string) string {
	return filepath.Join(dir, "cw-key-"+hostFileName(base))
}

// hostFileName is the platform at base in a file's name: its host, lower case,
// "_" for what a name does not take ("localhost:8011" → "localhost_8011").
func hostFileName(base string) string {
	return notInAFileName.ReplaceAllString(strings.ToLower(hostOf(base)), "_")
}

// ownKey is cw's key for the platform at base, made when there is none that
// can be read. It is made aside: another cw doing the same finds a whole one,
// and both go on with the one that got there first.
func (a *App) ownKey(base, dir string) (sshKey, error) {
	path := ownKeyPath(dir, base)
	if key, err := a.readOwnKey(path); err == nil {
		return key, nil
	}
	aside, err := os.MkdirTemp(dir, ".cw-key-*")
	if err != nil {
		return sshKey{}, err
	}
	defer os.RemoveAll(aside)
	made := filepath.Join(aside, "key")
	if _, err := a.keygen(false, "-q", "-t", "ed25519", "-N", "", "-C", "cw", "-f", made); err != nil {
		return sshKey{}, fmt.Errorf("making cw's own key with ssh-keygen: %w", err)
	}
	// A link, unlike a rename, never takes the place of another cw's key.
	if os.Link(made, path) != nil {
		if key, err := a.readOwnKey(path); err == nil {
			return key, nil
		}
		if err := os.Rename(made, path); err != nil {
			return sshKey{}, err
		}
	}
	key, err := a.readOwnKey(path)
	if err != nil {
		return sshKey{}, fmt.Errorf("reading the key cw made: %w", err)
	}
	return key, nil
}

// readOwnKey reads cw's key at path, its public half from the private one: a
// key that is cut off does not pass. ssh prefers the .pub, so that is put right.
func (a *App) readOwnKey(path string) (sshKey, error) {
	_ = os.Chmod(path, 0o600) // ssh-keygen and ssh take no key others can read
	line, err := a.keygen(false, "-y", "-P", "", "-f", path)
	if err != nil {
		return sshKey{}, err
	}
	words := strings.Fields(line)
	if len(words) < 2 || words[0] != "ssh-ed25519" {
		return sshKey{}, fmt.Errorf("%s is not a key cw made", path)
	}
	key := sshKey{path: path, public: words[0] + " " + words[1]}
	if beside, err := os.ReadFile(path + ".pub"); err != nil || !sameKey(string(beside), key.public) {
		_ = config.WritePrivate(path+".pub", []byte(key.public+" cw\n")) // ssh does without one
	}
	return key, nil
}

// forgetOwnKey deletes cw's key for the platform at base; it says whether there was one.
func (a *App) forgetOwnKey(base string) (bool, error) {
	if a.configErr != nil {
		return false, nil
	}
	path := ownKeyPath(filepath.Join(a.configDir, "ssh"), base)
	if err := forgetBeside(path); err != nil {
		return false, err
	}
	if err := os.Remove(path + ".pub"); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	err := os.Remove(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// forgetBeside deletes the certificates kept for the key at path, and the key
// beside each (putKeyBeside): one left there would go on opening its server.
func forgetBeside(path string) error {
	key, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		return err
	}
	var failed []error
	for _, entry := range entries {
		beside := filepath.Join(filepath.Dir(path), entry.Name())
		if beside == path || !entry.Type().IsRegular() {
			continue
		}
		if held, err := os.ReadFile(beside); err != nil || !bytes.Equal(held, key) {
			continue
		}
		for _, suffix := range []string{"-cert.pub", "-known_hosts", ".json", ""} {
			if err := os.Remove(beside + suffix); err != nil && !errors.Is(err, fs.ErrNotExist) {
				failed = append(failed, err)
			}
		}
	}
	return errors.Join(failed...)
}

// keygen runs ssh-keygen: where it may ask for a passphrase in this terminal,
// else with what it says in the error.
func (a *App) keygen(inTerminal bool, args ...string) (string, error) {
	if a.keygenRunner != nil {
		return a.keygenRunner(args...)
	}
	cmd := exec.Command("ssh-keygen", args...)
	if inTerminal {
		cmd.Stdin, cmd.Stderr = os.Stdin, os.Stderr
	}
	out, err := cmd.Output()
	var failed *exec.ExitError
	if errors.As(err, &failed) {
		return "", errors.New(cmp.Or(plainLine(string(failed.Stderr)), failed.Error()))
	}
	return string(out), err
}

// keyDigest is the SHA-256 of a public line's key.
func keyDigest(public string) [sha256.Size]byte {
	blob, _ := base64.StdEncoding.DecodeString(strings.Fields(public)[1])
	return sha256.Sum256(blob)
}

// fingerprint is a public key's, as ssh-keygen -l and the platform spell it.
func fingerprint(public string) string {
	digest := keyDigest(public)
	return "SHA256:" + base64.RawStdEncoding.EncodeToString(digest[:])
}

// approvalCode is what cw and the platform's page both show of a key, "7F3A-91C2",
// so that its owner approves this computer and not one in an address somebody sent.
func approvalCode(public string) string {
	digest := keyDigest(public)
	return fmt.Sprintf("%X-%X", digest[:2], digest[2:4])
}

// computerName is how the platform lists this computer; it finds a name itself for "".
func (a *App) computerName() string {
	name, err := a.hostname()
	if err != nil {
		return ""
	}
	return strings.TrimSuffix(plainLine(name), ".local")
}

// approvalAddress is the platform's page to approve a computer on, with the
// computer in its query.
func (a *App) approvalAddress(base, page, public string) (string, error) {
	address, err := onPlatform(base, page)
	if err != nil {
		return "", fmt.Errorf("%w to approve this computer on", err)
	}
	separator := "?"
	if strings.Contains(address, "?") {
		separator = "&"
	}
	return address + separator + "cw_key=" + queryValue(public) + "&cw_name=" + queryValue(a.computerName()), nil
}

// queryValue is text in a URL's query, a space as %20: not everything that
// reads one takes "+" for it.
func queryValue(text string) string {
	return strings.ReplaceAll(url.QueryEscape(text), "+", "%20")
}

// approveComputer is what a 403 for cw's own key means. For a computer the
// platform knows the refusal stands, and is returned. One it does not know is
// approved by its owner while cw waits: nil says to ask again. No error of its
// reads as silence (platform.NoAnswer): the platform did answer.
func (a *App) approveComputer(c *platform.Client, public string, refusal error) error {
	host := hostOf(c.Base)
	me, err := identity(context.Background(), c)
	if functionNotAllowed(err) {
		// The refusal's own words are left out: they send its reader after a role they may have.
		return fmt.Errorf("cannot tell whether %s knows this computer: the token needs whoami. "+
			"Tick it in My Settings → API Tokens and run the command again", host)
	}
	if err != nil {
		return fmt.Errorf("%w\ncw could not ask whether %s knows this computer: %v", refusal, host, err)
	}
	if me.Computers == nil {
		return fmt.Errorf("%s does not take cw's own key yet — it needs a newer platform version", c.Base)
	}
	if me.approved(public) {
		return refusal
	}
	address, err := a.approvalAddress(c.Base, me.Computers.ApproveURL, public)
	if err != nil {
		return err
	}
	// The browser may be signed in to another account, whose approval is not this one's.
	login := plainLine(me.Login)
	if !a.someoneIsThere() {
		return fmt.Errorf("%s does not know this computer yet: open this address on any computer, approve it there as %s "+
			"when it shows the code %s, and run the command again\n%s", host, login, approvalCode(public), address)
	}
	fmt.Fprintf(a.stderr, "cw: %s does not know this computer yet: approve it once in the browser, as %s, when it shows the code %s\n",
		host, login, approvalCode(public))
	a.openLink(address)
	return a.awaitApproval(c, public, login)
}

// awaitApproval asks the platform until it knows the computer. It reads
// nothing from the terminal: what is typed meanwhile is ssh's.
func (a *App) awaitApproval(c *platform.Client, public, login string) error {
	minutes := int(approvalWait.Minutes())
	fmt.Fprintf(a.stderr, "cw: waiting for the approval by %s, %d minutes at most (Ctrl-C stops)\n", login, minutes)
	ctx, stop := a.interrupt()
	defer stop()
	deadline, pause := a.clock().Add(approvalWait), approvalPoll
	var silence string // why the last question got no answer, and since when none did
	var since time.Time
	for a.clock().Before(deadline) {
		// A busy platform may ask for more than is left.
		if !a.wait(ctx, min(pause, deadline.Sub(a.clock()))) {
			break
		}
		me, err := identity(ctx, c)
		if err == nil && me.approved(public) {
			fmt.Fprintln(a.stderr, "cw: approved")
			return nil
		}
		why, silent := platform.NoAnswer(err)
		if silent && silence == "" {
			since = a.clock()
		}
		silence = why
		if pause, err = approvalPause(err); err != nil && ctx.Err() == nil {
			return err
		}
	}
	if ctx.Err() != nil {
		fmt.Fprintln(a.stderr, "\ncw: stopped waiting; the page can still approve this computer")
		return errStoppedWaiting
	}
	if silence != "" {
		return fmt.Errorf("%s has not answered since %s (%s): run the command again",
			hostOf(c.Base), since.Local().Format("15:04:05"), plainLine(silence))
	}
	return fmt.Errorf("%s did not approve this computer within %d minutes: run the command again to try once more", login, minutes)
}

// approvalPause is how long to wait before asking again after err, or why not
// to: a platform that is silent or busy for a while may still hear of the approval.
func approvalPause(err error) (time.Duration, error) {
	var refused *platform.APIError
	if errors.As(err, &refused) && refused.Status == http.StatusTooManyRequests {
		return max(refused.RetryAfter, approvalPoll), nil
	}
	if _, silent := platform.NoAnswer(err); silent {
		return approvalPoll, nil
	}
	return approvalPoll, err
}

// approved says whether the platform signs for the key with that public line.
func (me *whoamiData) approved(public string) bool {
	return me.Computers != nil && slices.Contains(me.Computers.Approved, fingerprint(public))
}

// someoneIsThere: a person at a terminal reads what cw says, and can answer.
func (a *App) someoneIsThere() bool { return a.stdinIsTerminal() && a.stderrIsTerminal() }
