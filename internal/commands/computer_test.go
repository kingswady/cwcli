package commands

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// madeKey is the public line of the nth key the tests' ssh-keygen makes: a real
// ed25519 blob, with the "+" and "/" of base64 in it.
func madeKey(n int) string {
	blob := []byte("\x00\x00\x00\x0bssh-ed25519\x00\x00\x00\x20")
	blob = append(blob, byte(n), 0xfb, 0xef, 0xbe, 0xff, 0xff, 0xff)
	blob = append(blob, bytes.Repeat([]byte{0xfb}, 25)...)
	return "ssh-ed25519 " + base64.StdEncoding.EncodeToString(blob)
}

// ownPublic is cw's own key in a test: the first one made.
var ownPublic = madeKey(1)

// testKeygen stands in for ssh-keygen: -t writes the next key, -y reads one it
// wrote. made counts them, read holds the files -y was asked for.
type testKeygen struct {
	made atomic.Int32
	mu   sync.Mutex
	read []string
}

func (k *testKeygen) run(args ...string) (string, error) {
	path := args[len(args)-1]
	if args[0] == "-y" {
		k.mu.Lock()
		k.read = append(k.read, path)
		k.mu.Unlock()
		raw, err := os.ReadFile(path)
		var n int
		if _, scanErr := fmt.Sscanf(string(raw), "PRIVATE %d.", &n); err != nil || scanErr != nil {
			return "", errors.New("invalid format")
		}
		return madeKey(n) + " cw\n", nil
	}
	n := int(k.made.Add(1))
	if err := os.WriteFile(path, []byte(fmt.Sprintf("PRIVATE %d.", n)), 0o600); err != nil {
		return "", err
	}
	return "", os.WriteFile(path+".pub", []byte(madeKey(n)+" cw\n"), 0o644)
}

// readOutside is the files read that are not in cw's own folder.
func (k *testKeygen) readOutside(h *harness) []string {
	var found []string
	for _, path := range k.read {
		if !strings.HasPrefix(path, h.app.configDir) {
			found = append(found, path)
		}
	}
	return found
}

// ownKeyFile is where cw keeps its key for the platform h is logged in to.
func ownKeyFile(h *harness) string {
	host := strings.TrimPrefix(h.env["CW_URL"], "http://")
	return filepath.Join(sshFolder(h), "cw-key-"+strings.ReplaceAll(host, ":", "_"))
}

// knowing has server's whoami name computers, as the platform does; nil is a
// platform from before cw's own keys.
func knowing(server *httptest.Server, computers any) *httptest.Server {
	next := server.Config.Handler
	server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/whoami") {
			next.ServeHTTP(w, r)
			return
		}
		answerWhoami(w, computers)
	})
	return server
}

func answerWhoami(w http.ResponseWriter, computers any) {
	me := map[string]any{"login": "ana@acme.test", "name": "Ana", "namespaces": []any{}}
	if computers != nil {
		me["computers"] = computers
	}
	json.NewEncoder(w).Encode(map[string]any{"data": me})
}

// approving is a platform that signs for cw's key once it is approved, which
// whoami says after that many polls.
type approving struct {
	*httptest.Server
	asked  []string
	polls  int
	after  int
	outage func(poll int) http.HandlerFunc
}

const approvePage = "/deployment/dashboard?menu=my_settings&settings_tab=ssh_keys"

func newApproving(t *testing.T, after int) *approving {
	t.Helper()
	p := &approving{after: after}
	p.Server = sshPlatform(t, inAnHour(), &p.asked)
	signs := p.Config.Handler
	p.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && p.polls <= p.after {
			p.asked = append(p.asked, "refused")
			refusal(http.StatusForbidden, "access_denied")(w, r)
			return
		}
		if !strings.HasSuffix(r.URL.Path, "/whoami") {
			signs.ServeHTTP(w, r)
			return
		}
		p.polls++
		if p.outage != nil {
			if answer := p.outage(p.polls); answer != nil {
				answer(w, r)
				return
			}
		}
		approved := []string{"SHA256:another"}
		if p.polls > p.after {
			approved = append(approved, fingerprint(ownPublic))
		}
		// The platform's links carry its own name, whichever cw is logged in to.
		answerWhoami(w, map[string]any{"approved": approved, "approve_url": "https://platform.example" + approvePage})
	})
	return p
}

// someoneAt puts a person at the terminal, whose clock goes on while cw waits.
func someoneAt(h *harness) *question {
	q := &question{}
	q.at(h)
	now := time.Now()
	h.app.clock = func() time.Time { return now }
	h.app.wait = func(ctx context.Context, d time.Duration) bool {
		now = now.Add(d)
		return ctx.Err() == nil
	}
	return q
}

func TestCwMakesItsOwnKeyOnce(t *testing.T) {
	var asked []string
	server := sshPlatform(t, soonOver(), &asked)
	h, _ := sshHarness(t, server)
	for range 2 {
		if code := h.run("servers", "ssh", "41"); code != 0 {
			t.Fatalf("exit %d: %s", code, h.stderr)
		}
	}
	if made := h.keygen.made.Load(); made != 1 || len(asked) != 2 {
		t.Errorf("%d keys made for %d certificates", made, len(asked))
	}
	for path, mode := range map[string]os.FileMode{ownKeyFile(h): 0o600, ownKeyFile(h) + ".pub": 0o600, sshFolder(h): 0o700} {
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != mode {
			t.Errorf("%s: %v %v, want %v", path, info, err, mode)
		}
	}
	if left, _ := filepath.Glob(filepath.Join(sshFolder(h), ".*")); len(left) != 0 {
		t.Errorf("left behind: %q", left)
	}
	if h.stdout.Len() != 0 {
		t.Errorf("stdout is the command's: %q", h.stdout)
	}
}

// While the platform answers, no file of the person's is read: neither one a
// variable names nor --key's.
func TestCwReadsNoKeyOfThePersonWhileThePlatformAnswers(t *testing.T) {
	var asked []string
	h, _ := sshHarness(t, sshPlatform(t, soonOver(), &asked))
	theirs := filepath.Join(h.env["HOME"], ".ssh", "id_ed25519")
	if err := os.Remove(theirs + ".pub"); err != nil {
		t.Fatal(err)
	}
	if code := h.run("servers", "ssh", "41"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.stderr)
	}
	if strings.Contains(h.stderr.String(), "not needed") {
		t.Errorf("stderr %q: nothing was named here", h.stderr)
	}
	if code := h.run("servers", "ssh", "41", "--key", "/nowhere/key"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.stderr)
	}
	want := "cw: --key was not needed: it names your linked key, for when " + strings.TrimPrefix(h.env["CW_URL"], "http://") + " does not answer\n"
	if strings.Count(h.stderr.String(), want) != 1 {
		t.Errorf("want %q in %q", want, h.stderr)
	}
	if read := h.keygen.readOutside(h); len(read) != 0 {
		t.Errorf("read %q", read)
	}
}

func TestEachPlatformHasItsOwnKey(t *testing.T) {
	h, _ := sshHarness(t, nil)
	dir, err := h.app.sshDir()
	if err != nil {
		t.Fatal(err)
	}
	for base, file := range map[string]string{
		"https://www.cloudwady.com":       "cw-key-www.cloudwady.com",
		"https://platform.example/a/path": "cw-key-platform.example",
		"http://localhost:8069":           "cw-key-localhost_8069",
		"http://[::1]:8069":               "cw-key-___1__8069",
	} {
		key, err := h.app.ownKey(base, dir)
		if err != nil || key.path != filepath.Join(dir, file) {
			t.Errorf("%s: %+v %v, want %s", base, key, err, file)
		}
	}
	if made := h.keygen.made.Load(); made != 4 {
		t.Errorf("%d keys for 4 platforms", made)
	}
}

// Without a private key that can be read there is none; the public half is
// always the private one's.
func TestAKeyThatCannotBeReadIsMadeAnew(t *testing.T) {
	for name, tc := range map[string]struct {
		private, public string
		want            string
	}{
		"empty":                 {"", madeKey(7), madeKey(1)},
		"half-written":          {"PRIV", madeKey(7), madeKey(1)},
		"no public half":        {"PRIVATE 7.", "", madeKey(7)},
		"another's public half": {"PRIVATE 7.", madeKey(8), madeKey(7)},
	} {
		t.Run(name, func(t *testing.T) {
			h, _ := sshHarness(t, nil)
			dir, _ := h.app.sshDir()
			path := filepath.Join(dir, "cw-key-platform.example")
			os.WriteFile(path, []byte(tc.private), 0o644)
			if tc.public != "" {
				os.WriteFile(path+".pub", []byte(tc.public), 0o644)
			}
			key, err := h.app.ownKey("https://platform.example", dir)
			if err != nil || key.public != tc.want {
				t.Fatalf("%q %v, want %q", key.public, err, tc.want)
			}
			if pub, _ := os.ReadFile(path + ".pub"); !sameKey(string(pub), tc.want) {
				t.Errorf("the .pub says %q", pub)
			}
			if info, _ := os.Stat(path); info.Mode().Perm() != 0o600 {
				t.Errorf("mode %v", info.Mode())
			}
		})
	}
}

func TestTwoCwAtOnceEndWithOneKey(t *testing.T) {
	h, _ := sshHarness(t, nil)
	dir, err := h.app.sshDir()
	if err != nil {
		t.Fatal(err)
	}
	const together = 8
	var ready, done sync.WaitGroup
	ready.Add(together)
	h.app.keygenRunner = func(args ...string) (string, error) {
		out, err := h.keygen.run(args...)
		switch {
		case args[0] != "-y": // all have made one before any puts it in place
			ready.Done()
			ready.Wait()
		case err != nil: // who found none still thinks so while others put theirs there
			time.Sleep(20 * time.Millisecond)
		}
		return out, err
	}
	keys := make([]string, together)
	for i := range together {
		done.Add(1)
		go func() {
			defer done.Done()
			key, err := h.app.ownKey("https://platform.example", dir)
			if err != nil {
				t.Error(err)
			}
			keys[i] = key.public
		}()
	}
	done.Wait()
	key, err := h.app.readOwnKey(filepath.Join(dir, "cw-key-platform.example"))
	for _, public := range keys {
		if err != nil || public != key.public {
			t.Errorf("one signs in with %q, the file is %q %v", public, key.public, err)
		}
	}
}

// A kept certificate is the old key's: with a new one it opens nothing.
func TestANewKeyAsksForANewCertificate(t *testing.T) {
	var asked []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		json.NewDecoder(r.Body).Decode(&body)
		asked = append(asked, body["public_key"])
		json.NewEncoder(w).Encode(map[string]any{"data": certificateAnswer("odoo", inAnHour())})
	}))
	t.Cleanup(server.Close)
	h, _ := sshHarness(t, server)
	for range 2 {
		if code := h.run("servers", "ssh", "41"); code != 0 {
			t.Fatalf("exit %d: %s", code, h.stderr)
		}
		if err := os.Remove(ownKeyFile(h)); err != nil {
			t.Fatal(err)
		}
	}
	if len(asked) != 2 || asked[0] != madeKey(1) || asked[1] != madeKey(2) {
		t.Errorf("asked with %q", asked)
	}
}

func TestWithoutSSHKeygenCwSaysSo(t *testing.T) {
	var asked []string
	h, ran := sshHarness(t, sshPlatform(t, inAnHour(), &asked))
	h.app.keygenRunner = func(...string) (string, error) { return "", exec.ErrNotFound }
	stopped(t, h, h.run("servers", "ssh", "41"), ran, "cw: making cw's own key with ssh-keygen: executable file not found")
}

// The real ssh-keygen makes a key ssh takes, and spells its fingerprint as cw does.
func TestTheRealSSHKeygen(t *testing.T) {
	if _, err := exec.LookPath("ssh-keygen"); err != nil {
		t.Skip("no ssh-keygen here")
	}
	h, _ := sshHarness(t, nil)
	h.app.keygenRunner = nil
	dir, err := h.app.sshDir() // has a space in it
	if err != nil {
		t.Fatal(err)
	}
	first, err := h.app.ownKey("https://platform.example", dir)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := h.app.ownKey("https://platform.example", dir); err != nil || again != first {
		t.Errorf("%+v %v, want %+v", again, err, first)
	}
	for _, file := range []string{first.path, first.path + ".pub"} {
		out, err := exec.Command("ssh-keygen", "-l", "-f", file).CombinedOutput()
		if err != nil || !strings.Contains(string(out), " "+fingerprint(first.public)+" ") {
			t.Errorf("%s: %s %v, want %s", file, out, err, fingerprint(first.public))
		}
	}
	whole, err := os.ReadFile(first.path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(first.path, whole[:len(whole)/2], 0o600); err != nil {
		t.Fatal(err)
	}
	anew, err := h.app.ownKey("https://platform.example", dir)
	if err != nil || anew.public == first.public || len(strings.Fields(anew.public)) != 2 {
		t.Errorf("%+v %v: half a key is made anew", anew, err)
	}
}

// The eight digits both sides show. The vector is the contract's rule done by hand.
func TestTheCodeAndTheFingerprint(t *testing.T) {
	const line = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIAABAgMEBQYHCAkKCwwNDg8QERITFBUWFxgZGhscHR4f"
	if got, want := approvalCode(line), "6640-2C94"; got != want {
		t.Errorf("code %s, want %s", got, want)
	}
	if got, want := fingerprint(line), "SHA256:ZkAslGjFiUHdGf/WUL8rQvkib4PTvQatUV0OUQSncCA"; got != want {
		t.Errorf("fingerprint %s, want %s", got, want)
	}
}

func TestAnUnknownComputerIsApprovedInTheBrowser(t *testing.T) {
	p := newApproving(t, 3)
	h, ran := sshHarness(t, p.Server)
	h.app.hostname = func() (string, error) { return "Ana's MacBook & Co.local", nil }
	q := someoneAt(h)
	if code := h.run("servers", "ssh", "41", "-u", "root", "--reason", "disk full", "--", "df", "-h"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.stderr)
	}
	if got := strings.Join(p.asked, ","); got != "refused,root|disk full" || p.polls != 4 {
		t.Errorf("asked %q, %d polls: once before the approval, once after it", got, p.polls)
	}
	if got, want := strings.Join(*ran, " "), sshCommandLine(h, "root", "root", "df", "-h"); got != want {
		t.Errorf("ssh\n got %s\nwant %s", got, want)
	}
	if len(q.opened) != 1 || !strings.HasPrefix(q.opened[0], p.URL+approvePage+"&cw_key=ssh-ed25519%20AAAA") {
		t.Fatalf("opened %q: the page on the host cw is logged in to", q.opened)
	}
	page, err := url.Parse(q.opened[0])
	if err != nil || page.Query().Get("cw_key") != ownPublic || page.Query().Get("cw_name") != "Ana's MacBook & Co" ||
		page.Query().Get("menu") != "my_settings" || page.Query().Get("settings_tab") != "ssh_keys" {
		t.Errorf("%v %v", page.Query(), err)
	}
	if !strings.ContainsAny(ownPublic, "+") || !strings.Contains(ownPublic, "/") || strings.Contains(page.RawQuery, "+") {
		t.Errorf("%s: a + in a query is a space", page.RawQuery)
	}
	host := strings.TrimPrefix(p.URL, "http://")
	want := "cw: " + host + " does not know this computer yet: approve it once in the browser, as ana@acme.test, when it shows the code " +
		approvalCode(ownPublic) + "\ncw: opening " + q.opened[0] + "\n" +
		"cw: waiting for the approval by ana@acme.test, 5 minutes at most (Ctrl-C stops)\ncw: approved\ncw: certificate 7 for root on 41, "
	if !strings.HasPrefix(h.stderr.String(), want) || h.stdout.Len() != 0 {
		t.Errorf("stderr\n got %q\nwant %q\nstdout %q", h.stderr, want, h.stdout)
	}
}

func TestAnAppsShellAsksForTheApprovalToo(t *testing.T) {
	var asked []string
	known := false
	server := appShellPlatform(t, shellAppRecord(), &asked, func(w http.ResponseWriter, mode string) {
		if known {
			signingShells(inAnHour())(w, mode)
			return
		}
		refusingShells(http.StatusForbidden, "access_denied", "Access denied")(w, mode)
	})
	computers := map[string]any{"approved": []string{}, "approve_url": approvePage}
	knowing(server, computers)
	h, ran := sshHarness(t, server)
	q := someoneAt(h)
	h.app.openBrowser = func(string) error {
		known, computers["approved"] = true, []string{fingerprint(ownPublic)}
		return errors.New("no desktop here")
	}
	if code := h.run("apps", "ssh", "shop"); code != 0 || strings.Join(*ran, " ") != appShellCommandLine(h, "shell") {
		t.Fatalf("exit %d, ssh %v, asked %q: %s", code, *ran, q.asked, h.stderr)
	}
	if strings.Join(asked, ",") != "shell,shell" || !strings.Contains(h.stderr.String(), "open the address yourself\n") {
		t.Errorf("asked %q, stderr %q", asked, h.stderr)
	}
}

// A platform that is busy or restarting meanwhile may still hear of the approval.
func TestWaitingForAnApprovalGoesOnThroughAnOutage(t *testing.T) {
	p := newApproving(t, 5)
	p.outage = func(poll int) http.HandlerFunc {
		return map[int]http.HandlerFunc{2: page(503), 3: func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Retry-After", "30")
			refusal(429, "rate_limited")(w, r)
		}, 4: refusal(500, "internal_error")}[poll]
	}
	h, ran := sshHarness(t, p.Server)
	someoneAt(h)
	start := h.app.clock()
	h.app.sshRunner = func(args []string) error {
		*ran = args
		// Polls 2, 3, 5 and 6 come two seconds after the one before.
		if took := h.app.clock().Sub(start); took != 38*time.Second {
			t.Errorf("waited %s", took)
		}
		return nil
	}
	if code := h.run("servers", "ssh", "41"); code != 0 || *ran == nil || p.polls != 6 {
		t.Errorf("exit %d, ssh %v, %d polls: %s", code, *ran, p.polls, h.stderr)
	}
}

// "5 minutes at most" holds for a platform that asks cw to come back later than that.
func TestWaitingForAnApprovalEndsInTimeForABusyPlatform(t *testing.T) {
	p := newApproving(t, 1000)
	p.outage = func(poll int) http.HandlerFunc {
		if poll == 1 {
			return nil
		}
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Retry-After", "420")
			refusal(429, "rate_limited")(w, r)
		}
	}
	h, _ := sshHarness(t, p.Server)
	someoneAt(h)
	start := h.app.clock()
	if code := h.run("servers", "ssh", "41"); code != 1 {
		t.Fatalf("exit %d: %s", code, h.stderr)
	}
	if took := h.app.clock().Sub(start); took > 5*time.Minute {
		t.Errorf("waited %s", took)
	}
}

func TestWaitingForAnApprovalEnds(t *testing.T) {
	t.Run("after five minutes", func(t *testing.T) {
		p := newApproving(t, 1000)
		h, ran := sshHarness(t, p.Server)
		someoneAt(h)
		stopped(t, h, h.run("servers", "ssh", "41", "-u", "root"), ran,
			"cw: ana@acme.test did not approve this computer within 5 minutes: run the command again to try once more\n")
		if p.polls != 151 || len(p.asked) != 1 {
			t.Errorf("%d polls, asked %q: every two seconds for five minutes", p.polls, p.asked)
		}
	})
	t.Run("after five minutes, the platform silent to the end", func(t *testing.T) {
		p := newApproving(t, 1000)
		p.outage = func(poll int) http.HandlerFunc {
			if poll == 2 || poll >= 5 { // it answered in between
				return page(503)
			}
			return nil
		}
		h, ran := sshHarness(t, p.Server)
		someoneAt(h)
		silentSince := h.app.clock().Add(8 * time.Second).Local().Format("15:04:05")
		stopped(t, h, h.run("servers", "ssh", "41", "-u", "root"), ran,
			"cw: "+strings.TrimPrefix(p.URL, "http://")+" has not answered since "+silentSince+" (HTTP 503): run the command again\n")
		if strings.Contains(h.stderr.String(), "did not approve") {
			t.Errorf("stderr %q: nobody knows that", h.stderr)
		}
	})
	t.Run("after five minutes, the platform back before", func(t *testing.T) {
		p := newApproving(t, 1000)
		p.outage = func(poll int) http.HandlerFunc {
			if poll > 1 && poll < 151 {
				return page(503)
			}
			return nil
		}
		h, ran := sshHarness(t, p.Server)
		someoneAt(h)
		stopped(t, h, h.run("servers", "ssh", "41"), ran, "cw: ana@acme.test did not approve this computer within 5 minutes")
	})
	t.Run("when the token is refused", func(t *testing.T) {
		p := newApproving(t, 1000)
		p.outage = func(poll int) http.HandlerFunc {
			return map[int]http.HandlerFunc{3: refusal(401, "invalid_token")}[poll]
		}
		h, ran := sshHarness(t, p.Server)
		someoneAt(h)
		stopped(t, h, h.run("servers", "ssh", "41"), ran, "run: cw login")
		if p.polls != 3 {
			t.Errorf("%d polls", p.polls)
		}
	})
	t.Run("on Ctrl-C", func(t *testing.T) {
		p := newApproving(t, 1000)
		h, ran := sshHarness(t, p.Server)
		someoneAt(h)
		ctx, stop := context.WithCancel(context.Background())
		h.app.interrupt = func() (context.Context, func()) { return ctx, stop }
		h.app.openBrowser = func(string) error { stop(); return nil }
		if code := h.run("servers", "ssh", "41"); code != exitInterrupted || *ran != nil || p.polls != 1 {
			t.Errorf("exit %d, ssh %v, %d polls", code, *ran, p.polls)
		}
		if !strings.HasSuffix(h.stderr.String(), "\ncw: stopped waiting; the page can still approve this computer\n") {
			t.Errorf("stderr %q", h.stderr)
		}
	})
}

// In a script nobody sees a page: cw says what to open, and where, and fails.
func TestWithoutATerminalTheAddressIsPrinted(t *testing.T) {
	for name, prepare := range map[string]func(h *harness){
		"no input":         func(h *harness) { h.app.stdinIsTerminal = func() bool { return false } },
		"stderr to a file": func(h *harness) { h.app.stderrIsTerminal = func() bool { return false } },
	} {
		t.Run(name, func(t *testing.T) {
			p := newApproving(t, 1)
			h, ran := sshHarness(t, p.Server)
			q := someoneAt(h)
			prepare(h)
			stopped(t, h, h.run("servers", "ssh", "41", "-u", "root", "--", "uptime"), ran,
				"does not know this computer yet: open this address on any computer, approve it there as ana@acme.test when it shows the code "+
					approvalCode(ownPublic)+", and run the command again\n"+p.URL+approvePage+"&cw_key=")
			if p.polls != 1 || len(q.opened) != 0 || h.stdout.Len() != 0 {
				t.Errorf("%d polls, opened %q, stdout %q", p.polls, q.opened, h.stdout)
			}
		})
	}
}

func TestAPlatformThatKnowsNoComputersIsTooOld(t *testing.T) {
	h, ran := sshHarness(t, knowing(sshRefusing(t, http.StatusForbidden, "access_denied", "Access denied"), nil))
	q := someoneAt(h)
	stopped(t, h, h.run("servers", "ssh", "41"), ran,
		"does not take cw's own key yet — it needs a newer platform version")
	if len(q.opened) != 0 {
		t.Errorf("opened %q", q.opened)
	}
}

// Refused, and then silent: a refusal stands, the linked key is not tried.
func TestARefusalStandsWhenWhoamiDoesNotAnswer(t *testing.T) {
	for name, tc := range map[string]struct {
		whoami http.HandlerFunc
		why    string
	}{
		"a page":        {page(503), "is down or restarting"},
		"no connection": {func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }, "cannot reach"},
	} {
		t.Run(name, func(t *testing.T) {
			p := newLinkedPlatform(t, linkedWeb())
			h, ran := signedIn(t, p)
			p.outage = func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/whoami") {
					tc.whoami(w, r)
					return
				}
				refusal(403, "access_denied")(w, r)
			}
			stopped(t, h, h.run("servers", "ssh", "41", "-u", "root"), ran, "cw: No\n"+accessHints["root"]+
				"\ncw could not ask whether "+p.host()+" knows this computer: ", tc.why)
		})
	}
}

// What the shell takes is beside the point when the token cannot ask: that
// alone is said, and nothing else is tried.
func TestATokenWithoutWhoamiIsToldThatAlone(t *testing.T) {
	p := newLinkedPlatform(t, linkedWeb())
	h, ran := signedIn(t, p)
	p.outage = func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/whoami") {
			refusal(403, "function_not_allowed")(w, r)
			return
		}
		refusal(403, "access_denied")(w, r)
	}
	stopped(t, h, h.run("servers", "ssh", "41", "-u", "root"), ran)
	want := "cw: cannot tell whether " + p.host() + " knows this computer: the token needs whoami. " +
		"Tick it in My Settings → API Tokens and run the command again\n"
	if h.stderr.String() != want {
		t.Errorf("stderr\n got %q\nwant %q", h.stderr, want)
	}
}

func TestThePageToApproveOnIsThePlatforms(t *testing.T) {
	p := newApproving(t, 1)
	knowing(p.Server, map[string]any{"approved": []string{}, "approve_url": "javascript:alert(1)"})
	h, ran := sshHarness(t, p.Server)
	q := someoneAt(h)
	stopped(t, h, h.run("servers", "ssh", "41"), ran, "the platform named no page to approve this computer on")
	if len(q.opened) != 0 {
		t.Errorf("opened %q", q.opened)
	}
}

func TestTheNameOfThisComputer(t *testing.T) {
	h := newHarness(t, nil)
	for name, want := range map[string]string{
		"laptop":                     "laptop",
		"Anas-MacBook.local":         "Anas-MacBook",
		"web.local.example":          "web.local.example",
		"  two\nlines\x1b[2J.local ": "two lines[2J",
		"":                           "",
	} {
		h.app.hostname = func() (string, error) { return name, nil }
		if got := h.app.computerName(); got != want {
			t.Errorf("%q: %q, want %q", name, got, want)
		}
	}
	h.app.hostname = func() (string, error) { return "", errors.New("no name") }
	if got := h.app.computerName(); got != "" {
		t.Errorf("%q: the platform names it", got)
	}
}

// ssh finds a certificate beside the key it is given, by the key's name: only so
// can it be told to sign in with nothing but the certificate.
func TestSSHGetsTheKeyBesideItsCertificate(t *testing.T) {
	var asked []string
	h, ran := sshHarness(t, sshPlatform(t, inAnHour(), &asked))
	beside := filepath.Join(sshFolder(h), "41-odoo")
	signIn := func(when string) {
		t.Helper()
		if code := h.run("servers", "ssh", "41"); code != 0 {
			t.Fatalf("%s: exit %d: %s", when, code, h.stderr)
		}
		own, err := os.ReadFile(ownKeyFile(h))
		if err != nil {
			t.Fatal(err)
		}
		if raw, err := os.ReadFile(beside); err != nil || string(raw) != string(own) {
			t.Errorf("%s: %q %v, want cw's key", when, raw, err)
		}
		if info, _ := os.Stat(beside); info == nil || info.Mode().Perm() != 0o600 {
			t.Errorf("%s: it is not 0600", when)
		}
		if (*ran)[1] != beside {
			t.Errorf("%s: ssh got %s", when, (*ran)[1])
		}
	}
	signIn("first")
	signIn("again")
	if err := os.Remove(beside); err != nil {
		t.Fatal(err)
	}
	signIn("gone, with the certificate still kept")
	if err := os.Remove(beside); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(beside, []byte("another key"), 0o644); err != nil {
		t.Fatal(err)
	}
	signIn("another key there")
	if left, _ := filepath.Glob(filepath.Join(sshFolder(h), ".*")); len(left) != 0 {
		t.Errorf("left behind: %q", left)
	}
}

// Without the key a kept certificate opens nothing: no copy of it may stay.
func TestLogoutDeletesTheKeyBesideEachCertificate(t *testing.T) {
	var asked []string
	h, _ := sshHarness(t, sshPlatform(t, inAnHour(), &asked))
	for _, account := range []string{"odoo", "root"} {
		if code := h.run("servers", "ssh", "41", "-u", account); code != 0 {
			t.Fatalf("exit %d: %s", code, h.stderr)
		}
	}
	other := filepath.Join(sshFolder(h), "52-odoo")
	for name, content := range map[string]string{"": "another platform's", ".json": `{"public_key": "ssh-ed25519 AAAAOTHER"}`} {
		if err := os.WriteFile(other+name, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if code := h.run("logout"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.stderr)
	}
	left, _ := filepath.Glob(filepath.Join(sshFolder(h), "41-*"))
	if len(left) != 0 {
		t.Errorf("left of the platform's: %q", left)
	}
	if _, err := os.Stat(other); err != nil {
		t.Errorf("another platform's is gone: %v", err)
	}
}

func TestLogoutDeletesThePlatformsKey(t *testing.T) {
	var asked []string
	server := sshPlatform(t, inAnHour(), &asked)
	h, _ := sshHarness(t, server)
	if code := h.run("servers", "ssh", "41"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.stderr)
	}
	other, err := h.app.ownKey("https://platform.example", sshFolder(h))
	if err != nil {
		t.Fatal(err)
	}
	said := "cw's key on this computer is deleted: remove the computer in My Settings → SSH Keys too.\n"
	if code := h.run("logout"); code != 0 || !strings.HasSuffix(h.stdout.String(), said) {
		t.Errorf("exit %d, stdout %q", code, h.stdout)
	}
	for _, path := range []string{ownKeyFile(h), ownKeyFile(h) + ".pub"} {
		if _, err := os.Stat(path); err == nil {
			t.Errorf("%s is still there", path)
		}
	}
	if _, err := os.Stat(other.path); err != nil {
		t.Errorf("another platform's key: %v", err)
	}
	h.stdout.Reset()
	if code := h.run("logout"); code != 0 || strings.Contains(h.stdout.String(), "key") {
		t.Errorf("exit %d, stdout %q: there was none", code, h.stdout)
	}
}

// lockedStore is a keychain that does not let go of a token.
type lockedStore struct{ memoryStore }

func (lockedStore) Delete(string) error { return errors.New("keychain: locked") }

// The key goes last: while cw is still logged in it stays, and once it is gone
// its owner is told so, whatever else failed.
func TestLogoutThatFailsHalfwaySaysWhatBecameOfTheKey(t *testing.T) {
	said := "cw's key on this computer is deleted: remove the computer in My Settings → SSH Keys too.\n"
	for name, tc := range map[string]struct {
		breaks  func(t *testing.T, h *harness)
		why     string
		deleted bool
	}{
		"the token stays": {func(_ *testing.T, h *harness) { h.app.secrets = lockedStore{memoryStore{}} }, "cw: keychain: locked\n", false},
		"the config cannot be saved": {func(t *testing.T, h *harness) {
			if err := os.MkdirAll(filepath.Join(h.app.configDir, "config.json", "in the way"), 0o700); err != nil {
				t.Fatal(err)
			}
		}, "cw: the token is forgotten, but saving the config failed: ", true},
	} {
		t.Run(name, func(t *testing.T) {
			var asked []string
			h, _ := sshHarness(t, sshPlatform(t, inAnHour(), &asked))
			if code := h.run("servers", "ssh", "41"); code != 0 {
				t.Fatalf("exit %d: %s", code, h.stderr)
			}
			h.stderr.Reset()
			tc.breaks(t, h)
			if code := h.run("logout"); code != 1 || !strings.HasPrefix(h.stderr.String(), tc.why) {
				t.Errorf("exit %d, stderr %q", code, h.stderr)
			}
			if _, err := os.Stat(ownKeyFile(h)); (err != nil) != tc.deleted {
				t.Errorf("the key file: %v", err)
			}
			if told := strings.HasSuffix(h.stdout.String(), said); told != tc.deleted {
				t.Errorf("stdout %q", h.stdout)
			}
		})
	}
}

func TestTheHelpSaysThatLogoutDeletesTheKey(t *testing.T) {
	for _, args := range [][]string{{"help"}, {"logout", "--help"}} {
		h := newHarness(t, nil)
		if code := h.run(args...); code != 0 {
			t.Errorf("%q: exit %d", args, code)
		}
		if got := h.stdout.String() + h.stderr.String(); !strings.Contains(got, "cw's own key") || !strings.Contains(got, "approved anew") {
			t.Errorf("%q says %q", args, got)
		}
	}
}
