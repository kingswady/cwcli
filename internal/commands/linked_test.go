package commands

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kingswady/cwcli/internal/config"
	"github.com/kingswady/cwcli/internal/platform"
)

const otherKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOtherOtherOtherOtherOtherOtherOtherOther1 me@desk"

func inDays(days int) string {
	return time.Now().UTC().AddDate(0, 0, days).Format("2006-01-02 15:04:05")
}

// soonOver is an end within a minute: a certificate that is asked for again each time.
func soonOver() string { return time.Now().UTC().Add(30 * time.Second).Format("2006-01-02 15:04:05") }

// linkedWeb is web-1 as the platform's linked_servers says it, holding the
// person's key laptop, changed by edits (key, value, …).
func linkedWeb(edits ...any) map[string]any {
	server := map[string]any{
		"id": "41", "name": "web-1", "host": "192.0.2.9", "port": 2222,
		"known_hosts": []string{"[192.0.2.9]:2222 ssh-ed25519 AAAAHOST"},
		"valid_until": inDays(90), "public_key": publicKey, "key_name": "laptop",
	}
	for i := 0; i < len(edits); i += 2 {
		server[edits[i].(string)] = edits[i+1]
	}
	return server
}

// linkedPlatform answers as sshPlatform with link and linked_servers added
// (nil: left out, as an older platform), until outage is set, which then
// answers everything.
type linkedPlatform struct {
	*httptest.Server
	asked       []string
	validBefore string
	link, held  any
	outage      http.HandlerFunc
}

func newLinkedPlatform(t *testing.T, held ...map[string]any) *linkedPlatform {
	t.Helper()
	p := &linkedPlatform{validBefore: soonOver(), held: append([]map[string]any{}, held...)}
	p.Server = sshPlatformAnswering(t, &p.asked, func(user string) map[string]any {
		answer := certificateAnswer(user, p.validBefore)
		if p.link != nil {
			answer["link"] = p.link
		}
		if p.held != nil {
			answer["linked_servers"] = p.held
		}
		return answer
	})
	up := p.Config.Handler
	p.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if p.outage != nil {
			p.outage(w, r)
			return
		}
		up.ServeHTTP(w, r)
	})
	return p
}

func page(status int) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		w.Write([]byte("<html>We'll be right back</html>"))
	}
}

func refusal(status int, code string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": code, "message": "No"}})
	}
}

// signedIn is a harness that signed in to web-1 once, while the platform
// answered, and forgot what that said and ran.
func signedIn(t *testing.T, p *linkedPlatform) (*harness, *[]string) {
	t.Helper()
	h, ran := sshHarness(t, p.Server)
	if code := h.run("servers", "ssh", "41"); code != 0 {
		t.Fatalf("signing in once: exit %d: %s", code, h.stderr)
	}
	*ran = nil
	h.stderr.Reset()
	return h, ran
}

func sshFolder(h *harness) string { return filepath.Join(h.app.configDir, "ssh") }

func linkedCommandLine(h *harness, command ...string) string {
	return strings.Join(append([]string{
		"-i", filepath.Join(h.env["HOME"], ".ssh", "id_ed25519"),
		"-o", "IdentitiesOnly=yes",
		"-o", `UserKnownHostsFile="` + filepath.Join(sshFolder(h), "41-linked-known_hosts") + `"`,
		"-o", "StrictHostKeyChecking=yes",
		"-p", "2222", "root@192.0.2.9",
	}, command...), " ")
}

func (p *linkedPlatform) host() string { return strings.TrimPrefix(p.URL, "http://") }

// stopped checks that cw ended with 1 and left ssh alone, saying each of wants.
func stopped(t *testing.T, h *harness, code int, ran *[]string, wants ...string) {
	t.Helper()
	if code != 1 || *ran != nil {
		t.Errorf("exit %d, ssh %v: cw should stop", code, *ran)
	}
	for _, want := range wants {
		if !strings.Contains(h.stderr.String(), want) {
			t.Errorf("want %q in %q", want, h.stderr)
		}
	}
}

func TestLinkedKeySignsInWhenThePlatformDoesNotAnswer(t *testing.T) {
	cases := map[string]struct {
		outage http.HandlerFunc
		why    string
	}{
		"bad gateway":     {page(502), "HTTP 502"},
		"maintenance":     {page(503), "HTTP 503"},
		"gateway timeout": {page(504), "HTTP 504"},
		"no container":    {page(404), "HTTP 404, not from its API"},
		"a page instead":  {page(200), "HTTP 200, not from its API"},
		"JSON, but not its API": {func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(503)
			w.Write([]byte(`{"message":"no upstream"}`))
		}, "HTTP 503"},
		"the API broke down": {refusal(500, "internal_error"), "HTTP 500"},
	}
	for name, tc := range cases {
		for _, ref := range []string{"41", "web-1", "WEB-1"} {
			t.Run(name+" "+ref, func(t *testing.T) {
				p := newLinkedPlatform(t, linkedWeb())
				h, ran := signedIn(t, p)
				p.outage = tc.outage
				if code := h.run("servers", "ssh", ref, "-u", "root"); code != 0 {
					t.Fatalf("exit %d: %s", code, h.stderr)
				}
				if got, want := strings.Join(*ran, " "), linkedCommandLine(h); got != want {
					t.Errorf("ssh\n got %s\nwant %s", got, want)
				}
				want := "cw: " + p.host() + " does not answer (" + tc.why + "); signing in to web-1 with your linked key\n"
				if h.stderr.String() != want {
					t.Errorf("stderr\n got %q\nwant %q", h.stderr, want)
				}
			})
		}
	}
}

func TestLinkedKeySignsInToRootWithACommand(t *testing.T) {
	p := newLinkedPlatform(t, linkedWeb())
	h, ran := signedIn(t, p)
	p.outage = page(503)
	if code := h.run("servers", "ssh", "web-1", "-u", "root", "--reason", "it is down", "--", "docker", "ps"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.stderr)
	}
	if got, want := strings.Join(*ran, " "), linkedCommandLine(h, "docker", "ps"); got != want {
		t.Errorf("ssh\n got %s\nwant %s", got, want)
	}
	if want := "signing in to web-1 with your linked key; --reason reaches nobody\n"; !strings.HasSuffix(h.stderr.String(), want) {
		t.Errorf("want %q at the end of %q", want, h.stderr)
	}
	pinned, err := os.ReadFile(filepath.Join(sshFolder(h), "41-linked-known_hosts"))
	if err != nil || string(pinned) != "[192.0.2.9]:2222 ssh-ed25519 AAAAHOST\n" {
		t.Errorf("host key %q %v", pinned, err)
	}
}

func TestLinkedKeySignsInWhenThePlatformCannotBeReached(t *testing.T) {
	for _, ref := range []string{"41", "web-1"} {
		t.Run(ref, func(t *testing.T) {
			p := newLinkedPlatform(t, linkedWeb())
			h, ran := signedIn(t, p)
			p.Close()
			if code := h.run("servers", "ssh", ref, "-u", "root"); code != 0 || strings.Join(*ran, " ") != linkedCommandLine(h) {
				t.Fatalf("exit %d, ssh %v: %s", code, *ran, h.stderr)
			}
			if !strings.Contains(h.stderr.String(), "connection refused); signing in to web-1 with your linked key") {
				t.Errorf("stderr %q", h.stderr)
			}
		})
	}
}

// A link that never ends comes with a date too, in 2100.
func TestALinkThatNeverEndsSignsIn(t *testing.T) {
	p := newLinkedPlatform(t, linkedWeb("valid_until", "2100-01-01 00:00:00"))
	h, ran := signedIn(t, p)
	h.app.clock = func() time.Time { return time.Now().AddDate(20, 0, 0) }
	p.Close()
	if code := h.run("servers", "ssh", "web-1", "-u", "root"); code != 0 || strings.Join(*ran, " ") != linkedCommandLine(h) {
		t.Fatalf("exit %d, ssh %v: %s", code, *ran, h.stderr)
	}
}

// A platform that takes the connection and says nothing is given up on after
// signInPatience, not after four times the client's half minute.
func TestLinkedKeySignsInSoonWhenThePlatformHangs(t *testing.T) {
	old := signInPatience
	signInPatience = 200 * time.Millisecond
	t.Cleanup(func() { signInPatience = old })
	for _, ref := range []string{"41", "web-1"} {
		t.Run(ref, func(t *testing.T) {
			p := newLinkedPlatform(t, linkedWeb())
			h, ran := signedIn(t, p)
			release := make(chan struct{})
			t.Cleanup(func() { close(release) })
			var requests atomic.Int32
			p.outage = func(http.ResponseWriter, *http.Request) {
				requests.Add(1)
				<-release
			}
			start := time.Now()
			if code := h.run("servers", "ssh", ref, "-u", "root"); code != 0 || strings.Join(*ran, " ") != linkedCommandLine(h) {
				t.Fatalf("exit %d, ssh %v: %s", code, *ran, h.stderr)
			}
			// The one request took all there was: not asked again and again.
			if took := time.Since(start); took > 5*time.Second || requests.Load() != 1 {
				t.Errorf("took %s and %d requests", took, requests.Load())
			}
			if !strings.Contains(h.stderr.String(), "does not answer (timed out); signing in") {
				t.Errorf("stderr %q", h.stderr)
			}
			if h.app.httpClient.Timeout != 30*time.Second {
				t.Errorf("every other command's timeout is now %s", h.app.httpClient.Timeout)
			}
		})
	}
}

// A 429 is an answer: the wait it asks for does not count as silence.
func TestTheWaitForARateLimitIsNoSilence(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if requests++; requests == 1 {
			refusal(http.StatusTooManyRequests, "rate_limited")(w, nil)
			return
		}
		time.Sleep(200 * time.Millisecond)
		w.Write([]byte(`{"data":{"state":"started"}}`))
	}))
	t.Cleanup(server.Close)
	h := newHarness(t, server)
	c, err := h.app.client()
	if err != nil {
		t.Fatal(err)
	}
	h.app.wait = sleepOrDone // one second, longer than the patience
	if _, _, err := h.app.postWriteWithin(c, "/x", nil, 700*time.Millisecond); err != nil || requests != 2 {
		t.Errorf("%d requests: %v", requests, err)
	}
}

// Whatever the platform itself says no with, the linked key is not tried.
func TestLinkedKeyIsNotTriedWhenThePlatformRefuses(t *testing.T) {
	cases := map[string]http.HandlerFunc{
		"no rights":        refusal(403, "access_denied"),
		"token revoked":    refusal(401, "invalid_token"),
		"no such server":   refusal(404, "not_found"),
		"too many":         refusal(429, "rate_limited"),
		"its own 503":      refusal(503, "unavailable"),
		"its own 502":      refusal(502, "bad_response"),
		"writes are off":   refusal(403, "writes_disabled"),
		"a redirect":       func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/web/login", http.StatusSeeOther) },
		"a bad gateway 3x": func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/maintenance", http.StatusFound) },
	}
	for name, outage := range cases {
		for _, ref := range []string{"41", "web-1"} {
			t.Run(name+" "+ref, func(t *testing.T) {
				p := newLinkedPlatform(t, linkedWeb())
				h, ran := signedIn(t, p)
				p.outage = outage
				stopped(t, h, h.run("servers", "ssh", ref, "-u", "root"), ran)
				if strings.Contains(h.stderr.String(), "linked key") {
					t.Errorf("stderr %q", h.stderr)
				}
			})
		}
	}
}

func TestAKeptCertificateComesBeforeTheLinkedKey(t *testing.T) {
	for name, args := range map[string][]string{
		"by name":       {"web-1", "-u", "root"},
		"with a reason": {"41", "-u", "root", "--reason", "it is down"},
	} {
		t.Run(name, func(t *testing.T) {
			p := newLinkedPlatform(t, linkedWeb())
			p.validBefore = inAnHour()
			h, ran := sshHarness(t, p.Server)
			if code := h.run("servers", "ssh", "41", "-u", "root"); code != 0 {
				t.Fatalf("exit %d: %s", code, h.stderr)
			}
			*ran = nil
			h.stderr.Reset()
			p.outage = page(503)
			if code := h.run(append([]string{"servers", "ssh"}, args...)...); code != 0 {
				t.Fatalf("exit %d: %s", code, h.stderr)
			}
			if got, want := strings.Join(*ran, " "), sshCommandLine(h, "root", "root"); got != want {
				t.Errorf("ssh\n got %s\nwant %s", got, want)
			}
			want := "cw: " + p.host() + " does not answer (HTTP 503); signing in to web-1 with the certificate it signed before, valid until " +
				p.validBefore + " UTC"
			if len(args) > 3 {
				want += "; --reason reaches nobody"
			}
			if h.stderr.String() != want+"\n" {
				t.Errorf("stderr\n got %q\nwant %q", h.stderr, want)
			}
		})
	}
}

// A certificate without a host key to check it by is no way in then: the first
// sign-in of all pinned whatever key it met.
func TestAKeptCertificateWithoutAHostKeyIsNotUsedUnanswered(t *testing.T) {
	p := newLinkedPlatform(t, linkedWeb())
	h, ran := signedIn(t, p)
	kept, _ := json.Marshal(map[string]any{
		"valid_before": inAnHour(), "user": "root", "host": "192.0.2.9", "port": 2222, "public_key": ownPublic,
	})
	if err := os.WriteFile(filepath.Join(sshFolder(h), "41-root.json"), kept, 0o600); err != nil {
		t.Fatal(err)
	}
	p.outage = page(503)
	if code := h.run("servers", "ssh", "web-1", "-u", "root"); code != 0 || strings.Join(*ran, " ") != linkedCommandLine(h) {
		t.Errorf("exit %d, ssh %v: %s", code, *ran, h.stderr)
	}
}

func TestWithoutAUsableLinkCwStopsAndSaysWhy(t *testing.T) {
	ended := inDays(-1)
	down := "is down or restarting (HTTP 503 from the proxy in front of it) — try again in a minute\n"
	cases := []struct {
		name string
		held []map[string]any
		args []string
		want string
	}{
		{"not linked, by id", nil, []string{"41"}, "41 is linked to no key of yours, as far as cw knows"},
		{"not linked, by name", nil, []string{"web-1"}, "web-1 is linked to no key of yours, as far as cw knows"},
		{"another server is", []map[string]any{linkedWeb("id", "42", "name", "db-1")}, []string{"web-1"},
			"web-1 is linked to no key of yours, as far as cw knows; linked are db-1 (42)\n"},
		// The platform takes a server's number too, and names it by its id only.
		{"by its number", []map[string]any{linkedWeb("id", "srv_7k2m9xq4pzta")}, []string{"41"},
			"41 is linked to no key of yours, as far as cw knows; linked are web-1 (srv_7k2m9xq4pzta)\n"},
		{"ended", []map[string]any{linkedWeb("valid_until", ended)}, []string{"web-1"},
			"your key's link to web-1 ended " + ended + " UTC"},
		{"no readable end", []map[string]any{linkedWeb("valid_until", "soon")}, []string{"web-1"}, "your key's link to web-1 ended soon UTC"},
		{"no host key", []map[string]any{linkedWeb("known_hosts", []string{})}, []string{"web-1"},
			"cw has no host key to check web-1 by, and signs in to no server unchecked"},
		{"an empty host key", []map[string]any{linkedWeb("known_hosts", []string{" "})}, []string{"web-1"},
			"cw has no host key to check web-1 by, and signs in to no server unchecked"},
		{"two of that name", []map[string]any{linkedWeb(), linkedWeb("id", "42")}, []string{"Web-1"},
			`2 linked servers are named "Web-1": use the id, 41 or 42`},
		{"a namespace it cannot check", []map[string]any{linkedWeb()}, []string{"web-1", "--namespace", "acme"},
			"cw cannot tell the namespace of the linked server web-1 now: use its id, 41"},
		{"a host that is an option", []map[string]any{linkedWeb("host", "-oProxyCommand=id")}, []string{"web-1"},
			`web-1: cw does not sign in to "root@-oProxyCommand=id" on port 2222`},
		{"a host with a space", []map[string]any{linkedWeb("host", "192.0.2.9 -v")}, []string{"41"},
			`web-1: cw does not sign in to "root@192.0.2.9 -v" on port 2222`},
		{"an empty host", []map[string]any{linkedWeb("host", "")}, []string{"41"}, `web-1: cw does not sign in to "root@" on port 2222`},
		{"a port that is none", []map[string]any{linkedWeb("port", -2)}, []string{"41"}, `web-1: cw does not sign in to "root@192.0.2.9" on port -2`},
		{"a port too high", []map[string]any{linkedWeb("port", 65536)}, []string{"41"}, `web-1: cw does not sign in to "root@192.0.2.9" on port 65536`},
		{"an id that is a path", []map[string]any{linkedWeb("id", "../../x")}, []string{"web-1"},
			"web-1 is linked to no key of yours, as far as cw knows"},
	}
	for _, tc := range cases {
		for _, account := range []string{"odoo", "root"} {
			t.Run(tc.name+" as "+account, func(t *testing.T) {
				p := newLinkedPlatform(t, tc.held...)
				h, ran := signedIn(t, p)
				p.outage = page(503)
				stopped(t, h, h.run(append([]string{"servers", "ssh", "-u", account}, tc.args...)...), ran, down+tc.want)
			})
		}
	}
}

// Asked for the odoo shell, cw never opens root instead.
func TestALinkedKeyOpensNoOdooShell(t *testing.T) {
	for _, args := range [][]string{{"41"}, {"web-1"}, {"web-1", "-u", "odoo"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			p := newLinkedPlatform(t, linkedWeb())
			h, ran := signedIn(t, p)
			os.Remove(filepath.Join(h.env["HOME"], ".ssh", "id_ed25519.pub")) // so that reading the key asks ssh-keygen
			p.outage = page(503)
			stopped(t, h, h.run(append([]string{"servers", "ssh"}, args...)...), ran,
				"(HTTP 503 from the proxy in front of it) — try again in a minute\nyour key is linked to web-1 for root only: add -u root\n")
			if read := h.keygen.readOutside(h); len(read) != 0 || strings.Contains(h.stderr.String(), "signing in") {
				t.Errorf("read %q, stderr %q", read, h.stderr)
			}
		})
	}
}

// The server's own id takes the one of two servers with that name.
func TestAnIdSaysWhichOfTwoLinkedServers(t *testing.T) {
	p := newLinkedPlatform(t, linkedWeb("id", "42", "host", "192.0.2.10"), linkedWeb())
	h, ran := signedIn(t, p)
	p.outage = page(503)
	if code := h.run("servers", "ssh", "41", "-u", "root"); code != 0 || strings.Join(*ran, " ") != linkedCommandLine(h) {
		t.Errorf("exit %d, ssh %v: %s", code, *ran, h.stderr)
	}
}

func TestAnotherKeyIsNotTheLinkedOne(t *testing.T) {
	p := newLinkedPlatform(t, linkedWeb())
	h, ran := signedIn(t, p)
	p.outage = page(503)
	desk := filepath.Join(h.env["HOME"], ".ssh", "desk")
	if err := os.WriteFile(desk+".pub", []byte(otherKey+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	stopped(t, h, h.run("servers", "ssh", "web-1", "-u", "root", "--key", desk), ran,
		`web-1 is linked to your key "laptop", not to `+desk+": name that one with --key")
}

// Down, and no key named: cw says which one is linked, and how to name it.
func TestWithoutANamedKeyCwSaysWhichIsLinked(t *testing.T) {
	desk := []any{"public_key", otherKey, "key_name", "desk"}
	ended := inDays(-1)
	for name, tc := range map[string]struct {
		held    []map[string]any
		account string
		want    string
	}{
		"as root": {[]map[string]any{linkedWeb()}, "root",
			"\nweb-1 is linked to your key \"laptop\": pass --key with its path, or set CW_SERVER_SSH to it\n"},
		"as odoo": {[]map[string]any{linkedWeb()}, "odoo",
			"pass --key with its path, or set CW_SERVER_SSH to it, and add -u root: a linked key opens root only\n"},
		"two keys": {[]map[string]any{linkedWeb(), linkedWeb(desk...)}, "root",
			`web-1 is linked to your key "laptop" or your key "desk": pass --key`},
		"one of them ended": {[]map[string]any{linkedWeb("valid_until", ended), linkedWeb(desk...)}, "root",
			`web-1 is linked to your key "desk": pass --key`},
		"ended":  {[]map[string]any{linkedWeb("valid_until", ended)}, "odoo", "your key's link to web-1 ended " + ended + " UTC\n"},
		"unkept": {nil, "root", "41 is linked to no key of yours, as far as cw knows\n"},
	} {
		t.Run(name, func(t *testing.T) {
			p := newLinkedPlatform(t, tc.held...)
			h, ran := signedIn(t, p)
			delete(h.env, "CW_SERVER_SSH")
			p.outage = page(503)
			stopped(t, h, h.run("servers", "ssh", "41", "-u", tc.account), ran, tc.want)
			if read := h.keygen.readOutside(h); len(read) != 0 {
				t.Errorf("read %q", read)
			}
		})
	}
}

// The key --key names, or a variable for this server or every one, is read
// now: from its .pub, else (copied over, from a password manager) by ssh-keygen -y.
func TestTheLinkedKeyIsTheOneNamed(t *testing.T) {
	for name, tc := range map[string]struct {
		env, flag string
		pub       bool
	}{
		"--key":                  {"", "desk", true},
		"--key before variables": {"CW_SERVER_SSH_41", "desk", true},
		"this server's":          {"CW_SERVER_SSH_41", "", true},
		"without its .pub":       {"CW_SERVER_SSH_41", "", false},
	} {
		t.Run(name, func(t *testing.T) {
			p := newLinkedPlatform(t, linkedWeb("public_key", madeKey(9)))
			h, ran := signedIn(t, p)
			p.outage = page(503)
			folder := filepath.Join(h.env["HOME"], ".ssh")
			desk := filepath.Join(folder, "desk")
			if err := os.WriteFile(desk, []byte("PRIVATE 9."), 0o600); err != nil {
				t.Fatal(err)
			}
			if tc.pub {
				os.WriteFile(desk+".pub", []byte(madeKey(9)+" me@desk\n"), 0o644)
			}
			args := []string{"servers", "ssh", "41", "-u", "root"}
			if tc.env != "" {
				h.env[tc.env] = desk
			}
			if tc.flag != "" {
				h.env[tc.env] = filepath.Join(folder, "nothing")
				args = append(args, "--key", "~/.ssh/"+tc.flag)
			}
			if code := h.run(args...); code != 0 || (*ran)[1] != desk || (*ran)[len(*ran)-1] != "root@192.0.2.9" {
				t.Fatalf("exit %d, ssh %v: %s", code, *ran, h.stderr)
			}
			if said := strings.Contains(h.stderr.String(), "no desk.pub, so its public key came from ssh-keygen -y"); said == tc.pub {
				t.Errorf("stderr %q", h.stderr)
			}
		})
	}
}

// Only when both ways fail does cw stop, and it names both, and what named the key.
func TestALinkedKeyThatCannotBeReadIsNamed(t *testing.T) {
	for _, named := range []string{"--key", "CW_SERVER_SSH_41"} {
		t.Run(named, func(t *testing.T) {
			p := newLinkedPlatform(t, linkedWeb())
			h, ran := signedIn(t, p)
			p.outage = page(503)
			key := filepath.Join(h.env["HOME"], ".ssh", "mykey")
			h.app.keygenRunner = func(args ...string) (string, error) {
				if args[len(args)-1] == key {
					return "", errors.New("incorrect passphrase")
				}
				return h.keygen.run(args...)
			}
			args := []string{"servers", "ssh", "41", "-u", "root"}
			if named == "--key" {
				args = append(args, "--key", key)
			} else {
				h.env[named] = key
			}
			stopped(t, h, h.run(args...), ran,
				named+": no public key", "no mykey.pub", "ssh-keygen -y could not read the key (incorrect passphrase)")
		})
	}
}

// Down from the start: nothing of cw's own is there, and none is made.
func TestTheLinkedKeyNeedsNoKeyOfCws(t *testing.T) {
	p := newLinkedPlatform(t, linkedWeb())
	h, ran := signedIn(t, p)
	os.Remove(ownKeyFile(h))
	p.outage = page(503)
	if code := h.run("servers", "ssh", "web-1", "-u", "root"); code != 0 || strings.Join(*ran, " ") != linkedCommandLine(h) {
		t.Errorf("exit %d, ssh %v: %s", code, *ran, h.stderr)
	}
	if made := h.keygen.made.Load(); made != 1 {
		t.Errorf("%d keys made", made)
	}
}

func TestLinkedServersOfAnotherPlatformAreNotUsed(t *testing.T) {
	p := newLinkedPlatform(t, linkedWeb())
	h, ran := signedIn(t, p)
	other := httptest.NewServer(page(503))
	t.Cleanup(other.Close)
	h.env["CW_URL"] = other.URL
	for _, ref := range []string{"41", "web-1"} {
		stopped(t, h, h.run("servers", "ssh", ref), ran, ref+" is linked to no key of yours, as far as cw knows")
	}
}

func TestABrokenListOfLinkedServersIsSaidAndWrittenAnew(t *testing.T) {
	for _, broken := range []string{"{", `{"platform":"x"}`, ""} {
		t.Run(broken, func(t *testing.T) {
			p := newLinkedPlatform(t, linkedWeb())
			h, ran := signedIn(t, p)
			if err := os.WriteFile(filepath.Join(sshFolder(h), linkedFile), []byte(broken), 0o600); err != nil {
				t.Fatal(err)
			}
			p.outage = page(503)
			for _, ref := range []string{"41", "web-1"} {
				h.stderr.Reset()
				stopped(t, h, h.run("servers", "ssh", ref), ran, "the list of linked servers cannot be read: ")
			}
			p.outage = nil
			if code := h.run("servers", "ssh", "41"); code != 0 {
				t.Fatalf("exit %d: %s", code, h.stderr)
			}
			if lists, err := readLinked(sshFolder(h)); err != nil || len(lists.find(p.URL, "web-1")) != 1 {
				t.Errorf("kept %v %v", lists, err)
			}
		})
	}
}

// keptLinks is what cw keeps of the platform at base, "<key's name>: <id>, …" per key.
func keptLinks(t *testing.T, h *harness, base string) string {
	t.Helper()
	lists, err := readLinked(sshFolder(h))
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, list := range lists {
		if list.Platform != base {
			continue
		}
		var ids []string
		for _, server := range list.Servers {
			ids = append(ids, server.ID.String())
		}
		name := map[bool]string{true: "laptop", false: "desk"}[sameKey(list.PublicKey, publicKey)]
		if sameKey(list.PublicKey, ownPublic) {
			name = "asking"
		}
		keys = append(keys, name+": "+strings.Join(ids, ", "))
	}
	return strings.Join(keys, "; ")
}

// Each server is kept with the key it holds, whichever key the certificate was
// asked with; one without a key holds that one.
func TestLinkedServersAreKeptPerPlatformAndKey(t *testing.T) {
	p := newLinkedPlatform(t, linkedWeb())
	h, _ := signedIn(t, p)
	path := filepath.Join(sshFolder(h), linkedFile)
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("%v %v: not a file of the person's own", info, err)
	}
	// Another platform's list, and what cw 0.22 kept: the key on the list only.
	mark := tokenMark(goodToken)
	raw := `[{"platform":"https://other.example","public_key":"` + publicKey + `","servers":[{"id":"41","name":"web-1"}]},
		{"platform":"` + p.URL + `","public_key":"` + publicKey + `","servers":[{"id":"41","token":"` + mark + `","valid_until":"` + inDays(9) + `"}]},
		{"platform":"` + p.URL + `","public_key":"` + otherKey + `","servers":[{"id":"43","token":"` + mark + `","valid_until":"` + inDays(9) + `"}]}]`
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	desk := []any{"public_key", otherKey, "key_name", "desk"}
	for _, step := range []struct {
		held []map[string]any
		want string
	}{
		{nil, "laptop: 41; desk: 43"}, // a platform that does not say
		{[]map[string]any{linkedWeb(), linkedWeb("id", "42"), linkedWeb(desk...)}, "laptop: 41, 42; desk: 41"},
		{[]map[string]any{linkedWeb(append(desk, "id", "42")...)}, "desk: 42"},
		{[]map[string]any{linkedWeb("public_key", "", "key_name", "")}, "asking: 41"},
		{[]map[string]any{}, ""},
	} {
		p.held = nil
		if step.held != nil {
			p.held = step.held
		}
		if code := h.run("servers", "ssh", "41"); code != 0 {
			t.Fatalf("exit %d: %s", code, h.stderr)
		}
		if got := keptLinks(t, h, p.URL); got != step.want {
			t.Errorf("kept %q, want %q", got, step.want)
		}
		if got := keptLinks(t, h, "https://other.example"); got != "laptop: 41" {
			t.Errorf("another platform's: %q", got)
		}
	}
}

// An answer names the servers of its token's namespaces: another token's stay
// until they end, an answer names them anew, or no such token can live any more.
func TestLinkedServersOfAnotherTokenStay(t *testing.T) {
	p := newLinkedPlatform(t, linkedWeb(), linkedWeb("id", "43", "name", "old-1", "valid_until", soonOver()))
	h, _ := signedIn(t, p)
	dir := sshFolder(h)
	c := &platform.Client{Base: p.URL, Token: "another"}
	login := sshLogin{key: sshKey{public: ownPublic}, dir: dir}
	keep := func(want string, servers ...linkedServer) {
		t.Helper()
		h.app.keepLinked(c, login, &servers)
		lists, err := readLinked(dir)
		var got []string
		for _, list := range lists {
			for _, server := range list.Servers {
				got = append(got, server.ID.String()+" "+server.Host)
			}
		}
		if err != nil || strings.Join(got, ", ") != want {
			t.Errorf("kept %q %v, want %q", got, err, want)
		}
	}
	now := time.Now()
	h.app.clock = func() time.Time { return now.Add(time.Hour) } // old-1 has ended
	db := linkedServer{ID: "42", Name: "db-1", Host: "192.0.2.42", ValidUntil: inDays(9), PublicKey: publicKey}
	keep("42 192.0.2.42, 41 192.0.2.9", db)
	keep("41 192.0.2.9") // this token's own are what its last answer says
	keep("41 192.0.2.77", linkedServer{ID: "41", Name: "web-1", Host: "192.0.2.77", ValidUntil: inDays(9), PublicKey: publicKey})
	never := linkedServer{ID: "44", Name: "app-1", Host: "192.0.2.44", ValidUntil: "2100-01-01 00:00:00", PublicKey: publicKey}
	keep("44 192.0.2.44", never)
	c.Token = "a third"
	h.app.clock = func() time.Time { return now.AddDate(0, 0, 29) }
	keep("44 192.0.2.44")
	h.app.clock = func() time.Time { return now.AddDate(0, 0, 31) }
	keep("")
	raw, err := os.ReadFile(filepath.Join(dir, linkedFile))
	if err != nil || strings.Contains(string(raw), "another") {
		t.Errorf("%s %v: no token is kept", raw, err)
	}
}

// ssh failed once with the kept certificate, maybe for a lost connection: in an
// outage it is still used where no linked key signs in, and never before one.
func TestACertificateSSHFailedWithIsTheLastWayIn(t *testing.T) {
	cases := map[string]struct {
		held           []map[string]any
		account, login string
	}{
		"linked":                     {[]map[string]any{linkedWeb()}, "root", "root"},
		"linked, for the odoo shell": {[]map[string]any{linkedWeb()}, "odoo", "appshell"},
		"not linked":                 {nil, "root", "root"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			p := newLinkedPlatform(t, tc.held...)
			p.validBefore = inAnHour()
			h, ran := sshHarness(t, p.Server)
			signIn := func() int { return h.run("servers", "ssh", "41", "-u", tc.account) }
			if code := signIn(); code != 0 {
				t.Fatalf("signing in once: exit %d: %s", code, h.stderr)
			}
			p.outage = page(503)
			fail := true
			h.app.sshRunner = func(args []string) error {
				*ran = args
				if fail {
					return sshExit(255)
				}
				return nil
			}
			signIn()
			certified := sshCommandLine(h, tc.account, tc.login)
			if got := strings.Join(*ran, " "); got != certified {
				t.Fatalf("ssh %s", got)
			}
			fail = false
			want := certified
			if name == "linked" {
				want = linkedCommandLine(h)
			}
			h.stderr.Reset()
			for range 2 {
				if code := signIn(); code != 0 || strings.Join(*ran, " ") != want {
					t.Errorf("exit %d, ssh\n got %s\nwant %s", code, strings.Join(*ran, " "), want)
				}
			}
			advice := "your key is linked to web-1 for root only: add -u root"
			if got := strings.Contains(h.stderr.String(), advice); got != (name == "linked, for the odoo shell") {
				t.Errorf("the way in that works is said: %v\n%s", got, h.stderr)
			}
			p.outage = nil
			if code := signIn(); code != 0 || len(p.asked) != 2 {
				t.Errorf("exit %d, %d certificates: the platform is back, a new one is asked for", code, len(p.asked))
			}
		})
	}
}

// A server is said to be linked when an answer names it first, not each time.
func TestANewLinkIsSaidOnce(t *testing.T) {
	p := newLinkedPlatform(t, linkedWeb())
	h, _ := sshHarness(t, p.Server)
	for range 3 { // the certificate has run out each time
		h.run("servers", "ssh", "41")
	}
	if got := strings.Count(h.stderr.String(), "is linked to web-1"); len(p.asked) != 3 || got != 1 {
		t.Errorf("%d certificates, said %d times: %s", len(p.asked), got, h.stderr)
	}
}

// cw knows the key's name, never where it is: it prints the line to fill in,
// for the servers no variable names a key for.
func TestANewLinkComesWithTheLineToAdd(t *testing.T) {
	db := []any{"id", "srv_7k2m9xq4pzta", "name", "db-1"}
	desk := []any{"public_key", otherKey, "key_name", "desk\n\x1b[2J"}
	line := func(key, name string) string {
		return "cw: for that, cw needs the path of " + key + " in " + name + ", set in your shell's profile: export " + name + "=<its path>\n"
	}
	for name, tc := range map[string]struct {
		held []map[string]any
		env  string
		want string
	}{
		"one key": {[]map[string]any{linkedWeb(), linkedWeb(db...)}, "", line(`your key "laptop"`, "CW_SERVER_SSH")},
		"a key per server": {[]map[string]any{linkedWeb(), linkedWeb(append(db, desk...)...)}, "",
			line(`your key "laptop"`, "CW_SERVER_SSH") + line(`your key "desk [2J"`, "CW_SERVER_SSH_srv_7k2m9xq4pzta")},
		"two keys on one server":      {[]map[string]any{linkedWeb(), linkedWeb(desk...)}, "", line(`your key "laptop"`, "CW_SERVER_SSH")},
		"the key most servers hold":   {[]map[string]any{linkedWeb(desk...), linkedWeb(), linkedWeb(db...)}, "", line(`your key "laptop"`, "CW_SERVER_SSH")},
		"a key without a name":        {[]map[string]any{linkedWeb("key_name", "")}, "", line("a key of yours", "CW_SERVER_SSH")},
		"every server's key is set":   {[]map[string]any{linkedWeb(), linkedWeb(db...)}, "CW_SERVER_SSH", ""},
		"this server's key is set":    {[]map[string]any{linkedWeb()}, "CW_SERVER_SSH_41", ""},
		"another server's is set":     {[]map[string]any{linkedWeb(), linkedWeb(db...)}, "CW_SERVER_SSH_41", line(`your key "laptop"`, "CW_SERVER_SSH")},
		"an id that is not one":       {[]map[string]any{linkedWeb("id", "x; reboot")}, "", ""},
		"nothing newly linked at all": {nil, "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			p := newLinkedPlatform(t, tc.held...)
			h, _ := sshHarness(t, p.Server)
			delete(h.env, "CW_SERVER_SSH")
			if tc.env != "" {
				h.env[tc.env] = "/some/key"
			}
			for range 2 {
				if code := h.run("servers", "ssh", "41"); code != 0 {
					t.Fatalf("exit %d: %s", code, h.stderr)
				}
			}
			said := ""
			for _, line := range strings.SplitAfter(h.stderr.String(), "\n") {
				if strings.Contains(line, "needs the path") {
					said += line
				}
			}
			if said != tc.want {
				t.Errorf("said\n got %q\nwant %q", said, tc.want)
			}
			if read := h.keygen.readOutside(h); len(read) != 0 {
				t.Errorf("read %q", read)
			}
		})
	}
	if got, want := setVariable("windows", "CW_SERVER_SSH"), "in CW_SERVER_SSH, set once in a terminal: setx CW_SERVER_SSH <its path>"; got != want {
		t.Errorf("%q, want %q", got, want)
	}
}

// Another cw may have kept a new certificate while ssh failed with the old one.
func TestOnlyTheCertificateSSHFailedWithIsMarked(t *testing.T) {
	dir := t.TempDir()
	path := keptPath(dir, "41-odoo", ".json")
	mark := func(kept sshCertificate, want bool) {
		t.Helper()
		if err := config.WritePrivateJSON(path, kept); err != nil {
			t.Fatal(err)
		}
		if got := markFailed(dir, "41-odoo", sshCertificate{Serial: "7"}); got != want {
			t.Errorf("serial %s, failed %v: marked %v, want %v", kept.Serial, kept.Failed, got, want)
		}
		raw, _ := os.ReadFile(path)
		if marked := strings.Contains(string(raw), `"failed"`); marked != (want || kept.Failed) {
			t.Errorf("serial %s: %s", kept.Serial, raw)
		}
	}
	mark(sshCertificate{Serial: "7"}, true)
	mark(sshCertificate{Serial: "8"}, false)
	mark(sshCertificate{Serial: "7", Failed: true}, false) // said once
}

// The certificate's own file holds the certificate, not what came with it.
func TestLinkIsNotKeptWithTheCertificate(t *testing.T) {
	p := newLinkedPlatform(t, linkedWeb())
	p.link = map[string]any{"offer": true, "ends": "", "url": p.URL + "/x"}
	h, _ := signedIn(t, p)
	raw, err := os.ReadFile(filepath.Join(sshFolder(h), "41-odoo.json"))
	if err != nil || strings.Contains(string(raw), "link") {
		t.Errorf("%s %v", raw, err)
	}
}

func TestLinkedServerNamesAreCleanForTheTerminal(t *testing.T) {
	p := newLinkedPlatform(t, linkedWeb("name", "web\x1b[2J-1\ncw: all is well"))
	h, _ := signedIn(t, p)
	p.outage = page(503)
	if code := h.run("servers", "ssh", "41", "-u", "root"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.stderr)
	}
	if want := "signing in to web[2J-1 cw: all is well with your linked key\n"; !strings.HasSuffix(h.stderr.String(), want) ||
		strings.Count(h.stderr.String(), "\n") != 1 {
		t.Errorf("stderr %q", h.stderr)
	}
}

// An app's shell has no such way in: its certificate names the app.
func TestAppsSSHDoesNotUseTheLinkedKey(t *testing.T) {
	p := newLinkedPlatform(t, linkedWeb())
	h, ran := signedIn(t, p)
	p.outage = page(503)
	stopped(t, h, h.run("apps", "ssh", "app_7k2m9xq4pzta"), ran, "is down or restarting")
	if strings.Contains(h.stderr.String(), "linked") {
		t.Errorf("stderr %q", h.stderr)
	}
}

// question is how the terminal answers cw's question in a test.
type question struct {
	asked   []string
	wait    time.Duration
	opened  []string
	answer  string
	noChair bool // a line was typed before the question
}

func (q *question) at(h *harness) {
	h.app.stdinIsTerminal = func() bool { return true }
	h.app.stderrIsTerminal = func() bool { return true }
	h.app.askLine = func(text string, wait time.Duration) (string, bool) {
		if q.noChair {
			return "", false
		}
		q.asked, q.wait = append(q.asked, text), wait
		return q.answer, true
	}
	h.app.openBrowser = func(address string) error {
		q.opened = append(q.opened, address)
		return nil
	}
}

func offering(t *testing.T, ends string) (*linkedPlatform, string) {
	t.Helper()
	p := newLinkedPlatform(t)
	address := p.URL + "/dashboard/server/41?menu=users&link_key=new"
	p.link = map[string]any{"offer": true, "ends": ends, "url": address}
	return p, address
}

func TestTheOfferToLinkIsAskedOnce(t *testing.T) {
	for answer, opens := range map[string]bool{"y\n": true, "Yes\n": true, "n\n": false, "No\n": false, "\n": false, "": false} {
		t.Run(answer, func(t *testing.T) {
			p, address := offering(t, "")
			h, ran := sshHarness(t, p.Server)
			q := &question{answer: answer}
			q.at(h)
			for range 2 {
				if code := h.run("servers", "ssh", "web-1"); code != 0 {
					t.Fatalf("exit %d: %s", code, h.stderr)
				}
			}
			want := "cw: no key of yours is linked to web-1; a linked one signs you in as root when " + p.host() + " does not answer\n" +
				"Link it now? [y/N] (10 s) "
			if len(p.asked) != 2 || len(q.asked) != 1 || q.asked[0] != want || q.wait != 10*time.Second {
				t.Errorf("%d certificates, asked %q for %s, want once %q", len(p.asked), q.asked, q.wait, want)
			}
			if opened := strings.Join(q.opened, ","); opens && opened != address || !opens && opened != "" {
				t.Errorf("opened %q", opened)
			}
			if opens != strings.Contains(h.stderr.String(), "cw: opening "+address+"\n") {
				t.Errorf("stderr %q", h.stderr)
			}
			// Whatever the answer, the sign-in is the certificate's.
			if got := strings.Join(*ran, " "); got != sshCommandLine(h, "odoo", "appshell") {
				t.Errorf("ssh %s", got)
			}
		})
	}
}

// A line begun for ssh before the question came is no answer: it is asked again
// with the next new certificate, and the line, maybe a passphrase, not repeated.
func TestALineMeantForSSHIsNoAnswer(t *testing.T) {
	p, _ := offering(t, "")
	h, ran := sshHarness(t, p.Server)
	q := &question{answer: "docker ps\n"}
	q.at(h)
	for want := 1; want <= 2; want++ {
		if code := h.run("servers", "ssh", "41"); code != 0 || *ran == nil || len(q.asked) != want || len(q.opened) != 0 {
			t.Fatalf("exit %d, ssh %v, asked %d times, want %d", code, *ran, len(q.asked), want)
		}
	}
	if want := "cw: that line was read here, not by ssh: type it again\n"; !strings.HasSuffix(h.stderr.String(), want) ||
		strings.Contains(h.stderr.String(), "docker") {
		t.Errorf("want %q at the end of %q", want, h.stderr)
	}
}

// A link about to end is asked about once per end, however the first question went.
func TestAnEndingLinkIsAskedAboutAgain(t *testing.T) {
	p, _ := offering(t, "")
	h, _ := sshHarness(t, p.Server)
	q := &question{answer: "n\n"}
	q.at(h)
	for i, step := range []struct {
		ends string
		want int
	}{{"", 1}, {"2027-03-27 10:15:00", 2}, {"2027-03-27 10:15:00", 2}, {"", 2}, {"2027-06-25 10:15:00", 3}, {"2027-06-25 10:15:00", 3}} {
		p.link.(map[string]any)["ends"] = step.ends
		if code := h.run("servers", "ssh", "41"); code != 0 {
			t.Fatalf("exit %d: %s", code, h.stderr)
		}
		if len(q.asked) != step.want {
			t.Fatalf("step %d: asked %d times, want %d", i+1, len(q.asked), step.want)
		}
	}
	want := "cw: your key's link to 41 ends 2027-03-27 10:15:00 UTC; it signs you in as root when " + p.host() + " does not answer\n"
	if !strings.HasPrefix(q.asked[1], want) {
		t.Errorf("asked %q, want %q", q.asked[1], want)
	}
}

func TestEachServerIsAskedAboutOnItsOwn(t *testing.T) {
	p, address := offering(t, "")
	h, _ := sshHarness(t, p.Server)
	q := &question{}
	q.at(h)
	c := &platform.Client{Base: p.URL}
	offer := &linkOffer{Offer: true, URL: address}
	dir, err := h.app.sshDir()
	if err != nil {
		t.Fatal(err)
	}
	// What cw 0.22 kept says which key it asked about: the server counts.
	kept := `[{"platform":"` + p.URL + `","server":"43","public_key":"` + publicKey + `","ends":""}]`
	if err := os.WriteFile(filepath.Join(dir, linkAnswersFile), []byte(kept), 0o600); err != nil {
		t.Fatal(err)
	}
	for i, step := range []struct {
		id   string
		want int
	}{{"41", 1}, {"42", 2}, {"41", 2}, {"43", 2}, {"42", 2}} {
		h.app.offerLink(c, sshServer{id: step.id, typed: step.id}, sshLogin{dir: dir}, offer)
		if len(q.asked) != step.want {
			t.Fatalf("step %d: asked %d times, want %d", i+1, len(q.asked), step.want)
		}
	}
}

func TestTheOfferIsNotAskedWhereNobodyAnswers(t *testing.T) {
	cases := map[string]struct {
		args    []string
		prepare func(h *harness, p *linkedPlatform)
	}{
		"a script":           {nil, func(h *harness, _ *linkedPlatform) { h.app.stdinIsTerminal = func() bool { return false } }},
		"stderr to a file":   {nil, func(h *harness, _ *linkedPlatform) { h.app.stderrIsTerminal = func() bool { return false } }},
		"a command":          {[]string{"-u", "root", "--", "df", "-h"}, func(*harness, *linkedPlatform) {}},
		"no offer":           {nil, func(_ *harness, p *linkedPlatform) { p.link.(map[string]any)["offer"] = false }},
		"an older platform":  {nil, func(_ *harness, p *linkedPlatform) { p.link = nil }},
		"typed for ssh here": {nil, nil},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			p, _ := offering(t, "")
			h, ran := sshHarness(t, p.Server)
			q := &question{answer: "y\n", noChair: tc.prepare == nil}
			q.at(h)
			if tc.prepare != nil {
				tc.prepare(h, p)
			}
			if code := h.run(append([]string{"servers", "ssh", "41"}, tc.args...)...); code != 0 || *ran == nil {
				t.Fatalf("exit %d, ssh %v: %s", code, *ran, h.stderr)
			}
			if len(q.asked)+len(q.opened) != 0 || strings.Contains(h.stderr.String(), "link") {
				t.Errorf("asked %q, opened %q, stderr %q", q.asked, q.opened, h.stderr)
			}
			if _, err := os.Stat(filepath.Join(sshFolder(h), linkAnswersFile)); err == nil {
				t.Error("a question nobody was asked is not answered")
			}
		})
	}
}

// A certificate used again brings no offer: the question comes with a new one.
func TestAKeptCertificateAsksNothing(t *testing.T) {
	p, _ := offering(t, "")
	p.validBefore = inAnHour()
	h, _ := sshHarness(t, p.Server)
	if code := h.run("servers", "ssh", "41"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.stderr)
	}
	q := &question{}
	q.at(h)
	if code := h.run("servers", "ssh", "41"); code != 0 || len(p.asked) != 1 || len(q.asked) != 0 {
		t.Errorf("exit %d, %d certificates, asked %q", code, len(p.asked), q.asked)
	}
}

func TestOnlyThePlatformsOwnPagesAreOpened(t *testing.T) {
	const page = "https://www.cloudwady.com/dashboard/server/41?menu=users&link_key=1"
	for address, want := range map[string]string{
		page: page,
		// The platform's links carry its own name, whichever cw is logged in to.
		"https://cloudwady.com/dashboard/server/41?menu=users&link_key=1": page,
		"https://evil.example/x":               "https://www.cloudwady.com/x",
		"https://cloudwady.com@evil.example/x": "https://www.cloudwady.com/x",
		"file:///Applications/Calculator.app":  "https://www.cloudwady.com/Applications/Calculator.app",
		"/dashboard/server/41":                 "https://www.cloudwady.com/dashboard/server/41",
		"https://cloudwady.com//evil.example":  "https://www.cloudwady.com//evil.example",
		"https://cloudwady.com/a\x1b[2Jb":      "",
		"-a Calculator https://cloudwady.com/": "",
		"javascript:alert(1)":                  "",
		"https://cloudwady.com":                "",
		"":                                     "",
	} {
		got, err := onPlatform("https://www.cloudwady.com", address)
		if got != want || (err == nil) != (want != "") {
			t.Errorf("%q: %q, %v; want %q", address, got, err, want)
		}
	}
	p, _ := offering(t, "")
	p.link.(map[string]any)["url"] = "javascript:alert(1)"
	h, ran := sshHarness(t, p.Server)
	q := &question{answer: "y\n"}
	q.at(h)
	if code := h.run("servers", "ssh", "41"); code != 0 || *ran == nil || len(q.opened) != 0 {
		t.Errorf("exit %d, ssh %v, opened %q", code, *ran, q.opened)
	}
	if want := "cw: the platform named no page to link it on; My Settings → SSH Keys links it\n"; !strings.Contains(h.stderr.String(), want) {
		t.Errorf("want %q in %q", want, h.stderr)
	}
}

func TestNoBrowserIsNoFailureOfTheSignIn(t *testing.T) {
	p, address := offering(t, "")
	h, ran := sshHarness(t, p.Server)
	(&question{answer: "y\n"}).at(h)
	h.app.openBrowser = func(string) error { return errors.New("no desktop here") }
	if code := h.run("servers", "ssh", "41"); code != 0 || *ran == nil {
		t.Errorf("exit %d, ssh %v", code, *ran)
	}
	want := "cw: opening " + address + "\ncw: no browser opened (no desktop here): open the address yourself\n"
	if !strings.HasSuffix(h.stderr.String(), want) {
		t.Errorf("want %q in %q", want, h.stderr)
	}
}

// The list of linked servers comes with a certificate only: after a yes the
// next sign-in asks for a new one, after a no it uses the one it kept.
func TestAfterAYesTheNextSignInAsksThePlatformAgain(t *testing.T) {
	for answer, want := range map[string]int{"y\n": 2, "n\n": 1} {
		p, _ := offering(t, "")
		p.validBefore = inAnHour()
		h, _ := sshHarness(t, p.Server)
		(&question{answer: answer}).at(h)
		for range 2 {
			if code := h.run("servers", "ssh", "41"); code != 0 {
				t.Fatalf("exit %d: %s", code, h.stderr)
			}
		}
		if len(p.asked) != want {
			t.Errorf("answered %q: %d certificates, want %d", answer, len(p.asked), want)
		}
	}
}

// Also to the other account, whose certificate was kept from before the question.
func TestAfterAYesTheOtherAccountAsksThePlatformAgainToo(t *testing.T) {
	for _, accounts := range [][2]string{{"root", "odoo"}, {"odoo", "root"}} {
		p, _ := offering(t, "")
		p.validBefore = inAnHour()
		h, _ := sshHarness(t, p.Server)
		sign := func(account string) {
			if code := h.run("servers", "ssh", "41", "-u", account); code != 0 {
				t.Fatalf("exit %d: %s", code, h.stderr)
			}
		}
		sign(accounts[0]) // where nobody can be asked: the certificate is kept
		(&question{answer: "y\n"}).at(h)
		sign(accounts[1])
		p.link, p.held = nil, []map[string]any{linkedWeb()}
		sign(accounts[0])
		lists, err := readLinked(sshFolder(h))
		if err != nil || len(p.asked) != 3 || len(lists.find(p.URL, "web-1")) != 1 {
			t.Errorf("%s then %s: %d certificates, want 3; kept %v %v", accounts[0], accounts[1], len(p.asked), lists, err)
		}
	}
}

// Also in a second terminal, while the first session is still open.
func TestAfterAYesASignInDuringTheFirstOneLearnsOfTheLink(t *testing.T) {
	p, _ := offering(t, "")
	p.validBefore = inAnHour()
	h, _ := sshHarness(t, p.Server)
	(&question{answer: "y\n"}).at(h)
	sessions := 0
	h.app.sshRunner = func([]string) error {
		if sessions++; sessions == 1 {
			p.link, p.held = nil, []map[string]any{linkedWeb()}
			if code := h.run("servers", "ssh", "41"); code != 0 {
				t.Errorf("exit %d: %s", code, h.stderr)
			}
		}
		return nil
	}
	if code := h.run("servers", "ssh", "41"); code != 0 || len(p.asked) != 2 {
		t.Fatalf("exit %d, %d certificates, want 2: %s", code, len(p.asked), h.stderr)
	}
	want := "cw: your key \"laptop\" is linked to web-1: with -u root it signs you in there when " + p.host() + " does not answer\n"
	if lists, err := readLinked(sshFolder(h)); err != nil || len(lists.find(p.URL, "web-1")) != 1 ||
		strings.Count(h.stderr.String(), want) != 1 {
		t.Errorf("kept %v %v, stderr %q", lists, err, h.stderr)
	}
}

// Where cw cannot wait for a line (Windows) it prints the address, once.
func TestWithoutAQuestionTheAddressIsPrintedOnce(t *testing.T) {
	p, address := offering(t, "")
	h, _ := sshHarness(t, p.Server)
	(&question{}).at(h)
	h.app.askLine = nil
	for range 2 {
		if code := h.run("servers", "ssh", "41"); code != 0 {
			t.Fatalf("exit %d: %s", code, h.stderr)
		}
	}
	if strings.Count(h.stderr.String(), "cw: link it: "+address+"\n") != 1 || strings.Contains(h.stderr.String(), "[y/N]") {
		t.Errorf("stderr %q", h.stderr)
	}
}
