package commands

import (
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kingswady/cwcli/internal/config"
)

var (
	web1 = vpnServer{ID: "srv_7k2m9xq4pzta", Name: "web-1", Address: "100.64.12.2"}
	web0 = vpnServer{ID: "srv_9m2x7k4q8tzn", Name: "web-0", Address: "100.64.12.3"}
	db2  = vpnServer{ID: "srv_4n8x2k7q9mzt", Name: "db-2", Address: "100.64.12.4"}
)

// vpnHarness is cw run from a script, its folder where macOS has it: with a space.
func vpnHarness(t *testing.T, server *httptest.Server) *harness {
	t.Helper()
	h := writeHarness(t, server, false, "")
	h.app.configDir = filepath.Join(t.TempDir(), "Application Support", "cw")
	return h
}

// vpnDirOf is where h keeps VPN files for the platform it talks to.
func vpnDirOf(h *harness) string {
	return filepath.Join(h.app.configDir, "vpn", hostFileName(h.env["CW_URL"]))
}

// whoamiOf is whoami's answer: namespaces as code and vpn_file pairs.
func whoamiOf(namespaces ...[2]string) answer {
	listed := []any{}
	for _, ns := range namespaces {
		listed = append(listed, map[string]any{"name": strings.ToUpper(ns[0]), "code": ns[0], "level": "admin", "vpn_file": ns[1]})
	}
	return ok(200, map[string]any{"login": "ana@acme.test", "namespaces": listed})
}

// vpnDeviceOf is a device as the API lists it.
func vpnDeviceOf(id, name, namespace, public, state string) map[string]any {
	return map[string]any{
		"id": id, "name": name, "namespace": namespace, "address": "100.64.12.21", "public_key": public,
		"state": state, "last_seen": nil,
	}
}

// serverKey is a server's WireGuard public key, made up from its name.
func serverKey(name string) string {
	return base64.StdEncoding.EncodeToString([]byte(fmt.Sprintf("%-32s", name)))
}

// platformFile is a device's file as the platform makes it: no PrivateKey line.
func platformFile(servers ...vpnServer) string {
	lines := []string{
		"[Interface]", "# laptop, ACME: the PrivateKey line is made on this device",
		"Address = 100.64.12.21/32", "MTU = 1420",
	}
	for _, s := range servers {
		lines = append(lines, "", "[Peer]  # "+s.Name, "PublicKey = "+serverKey(s.Name), "Endpoint = 192.0.2.9:51820",
			"AllowedIPs = "+s.Address+"/32", "PersistentKeepalive = 25")
	}
	return strings.Join(lines, "\n") + "\n"
}

// withKey is file with the PrivateKey line where cw puts it.
func withKey(file, private string) string {
	return strings.Replace(file, "[Interface]\n", "[Interface]\nPrivateKey = "+private+"\n", 1)
}

// fileAnswer is the platform's answer for a device's file.
func fileAnswer(device map[string]any, filename string, servers ...vpnServer) map[string]any {
	listed := []map[string]any{}
	for _, s := range servers {
		listed = append(listed, map[string]any{"id": s.ID.String(), "name": s.Name, "address": s.Address})
	}
	return map[string]any{"device": device, "config": platformFile(servers...), "filename": filename, "servers": listed}
}

// keepKey puts a key for tunnel in h's folder, and file with it beside it unless "".
func keepKey(t *testing.T, h *harness, tunnel, file string) (vpnKey, tunnelFiles) {
	t.Helper()
	key, err := newVPNKey()
	if err != nil {
		t.Fatal(err)
	}
	files := filesOf(vpnDirOf(h), tunnel)
	if err := config.WritePrivate(files.key, []byte(key.private+"\n")); err != nil {
		t.Fatal(err)
	}
	if file != "" {
		if err := config.WritePrivate(files.conf, []byte(withKey(file, key.private))); err != nil {
			t.Fatal(err)
		}
	}
	return key, files
}

// noPrivateKeySent fails when a request carried the private key, in its URL or its body.
func noPrivateKeySent(t *testing.T, api *writeAPI, private string) {
	t.Helper()
	for _, request := range api.seen {
		if strings.Contains(request, private) {
			t.Errorf("the private key went to the platform: %s", request)
		}
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func checkMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != want {
		t.Errorf("%s: %v %v, want %o", path, info, err, want)
	}
}

func TestVPNAddMakesTheKeyHereAndSendsOnlyItsPublicHalf(t *testing.T) {
	added := vpnDeviceOf("vpn_4n8x2k7q9mzt", "laptop", "acme-production-eu", "made-up", "active")
	server, api := newWriteAPI(t, map[string][]answer{
		// The file is named for the tunnel: a code longer than 15 characters is cut, its id after it.
		"GET /whoami":       {whoamiOf([2]string{"acme-production-eu", "acme-producti-7.conf"})},
		"POST /vpn/devices": {ok(200, fileAnswer(added, "acme-producti-7.conf", web1, db2))},
	})
	h := vpnHarness(t, server)
	if code := h.run("vpn", "add"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.stderr)
	}
	if len(api.posts) != 1 || api.posts[0].path != "/vpn/devices" || !strings.HasPrefix(api.posts[0].key, "cw-") {
		t.Fatalf("posts %+v", api.posts)
	}
	body := api.posts[0].body
	public, _ := body["public_key"].(string)
	if len(body) != 3 || body["name"] != "laptop" || body["namespace"] != "acme-production-eu" || public == "" {
		t.Errorf("body %v: the public key, the computer's name and the namespace, nothing else", body)
	}
	files := filesOf(vpnDirOf(h), "acme-producti-7")
	checkMode(t, vpnDirOf(h), 0o700)
	checkMode(t, files.key, 0o600)
	checkMode(t, files.conf, 0o600)
	key, err := vpnKeyOf(readFile(t, files.key))
	if err != nil || key.public != public {
		t.Fatalf("the key kept is not the one whose public half was sent: %v %q %q", err, key.public, public)
	}
	if got, want := readFile(t, files.conf), withKey(platformFile(web1, db2), key.private); got != want {
		t.Errorf("file\n%s\nwant\n%s", got, want)
	}
	noPrivateKeySent(t, api, key.private)
	for _, want := range []string{"Added laptop to acme-production-eu, at 100.64.12.21.", "It reaches 2 servers:",
		"  web-1  100.64.12.2", "  db-2   100.64.12.4", "Its file: " + files.conf} {
		if !strings.Contains(h.stdout.String(), want) {
			t.Errorf("no %q in\n%s", want, h.stdout)
		}
	}
	if want := "Bring it up: sudo wg-quick up '" + files.conf + "'"; !strings.Contains(h.stderr.String(), want) {
		t.Errorf("no %q in %s", want, h.stderr)
	}
}

func TestVPNAddRefusesASecondKeyUnlessForced(t *testing.T) {
	added := vpnDeviceOf("vpn_4n8x2k7q9mzt", "work", "acme", "made-up", "active")
	server, api := newWriteAPI(t, map[string][]answer{
		"GET /whoami":       {whoamiOf([2]string{"beta", "beta.conf"}, [2]string{"acme", "acme.conf"})},
		"POST /vpn/devices": {ok(200, fileAnswer(added, "acme.conf", web1))},
	})
	h := vpnHarness(t, server)
	old, files := keepKey(t, h, "acme", platformFile(web1))
	if code := h.run("vpn", "add", "--namespace", "acme", "--name", "work"); code != 1 {
		t.Fatalf("exit %d: %s", code, h.stderr)
	}
	if !strings.Contains(h.stderr.String(), files.key) || !strings.Contains(h.stderr.String(), "--force") || len(api.posts) != 0 {
		t.Errorf("posts %v, stderr %s: refused before anything is added, naming the file", api.posts, h.stderr)
	}
	if code := h.run("vpn", "add", "--namespace", "acme", "--name", "work", "--force"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.stderr)
	}
	key, err := vpnKeyOf(readFile(t, files.key))
	if err != nil || key.private == old.private || len(api.posts) != 1 || api.posts[0].body["public_key"] != key.public {
		t.Errorf("--force: a new key, its device added: %v %+v", err, api.posts)
	}
	if !strings.Contains(h.stderr.String(), "replaced the key in "+files.key) {
		t.Errorf("stderr %s", h.stderr)
	}
}

// The answer must name the file as whoami did: cw checked that one before adding.
func TestVPNAddWritesOnlyTheFileWhoamiNamed(t *testing.T) {
	added := vpnDeviceOf("vpn_4n8x2k7q9mzt", "laptop", "acme", "made-up", "active")
	server, _ := newWriteAPI(t, map[string][]answer{
		"GET /whoami":       {whoamiOf([2]string{"acme", "acme.conf"})},
		"POST /vpn/devices": {ok(200, fileAnswer(added, "other.conf", web1))},
	})
	h := vpnHarness(t, server)
	if code := h.run("vpn", "add"); code != 1 {
		t.Fatalf("exit %d: %s", code, h.stderr)
	}
	for _, want := range []string{"named the file other.conf, not acme.conf as whoami said", "cw vpn remove vpn_4n8x2k7q9mzt"} {
		if !strings.Contains(h.stderr.String(), want) {
			t.Errorf("no %q in %s", want, h.stderr)
		}
	}
	if entries, _ := os.ReadDir(vpnDirOf(h)); len(entries) != 0 {
		t.Errorf("wrote %v", entries)
	}
}

// Before anything is added, whoami names the namespace and its file.
func TestVPNAddAsksWhoamiForTheNamespaceAndItsFile(t *testing.T) {
	cases := []struct {
		name   string
		whoami answer
		args   []string
		want   string
	}{
		{"no whoami", refuse(403, "function_not_allowed", "This token may not call whoami", ""), nil,
			"cw vpn add needs whoami ticked"},
		{"not the token's", whoamiOf([2]string{"acme", "acme.conf"}), []string{"--namespace", "beta"},
			`this token has no namespace "beta": cw namespaces lists their codes`},
		{"an older platform", whoamiOf([2]string{"acme", ""}), nil, "does not name the VPN's file yet"},
		{"no tunnel's name", whoamiOf([2]string{"acme", "../acme.conf"}), nil, `names the file "../acme.conf"`},
	}
	for _, c := range cases {
		server, api := newWriteAPI(t, map[string][]answer{"GET /whoami": {c.whoami}})
		h := vpnHarness(t, server)
		if code := h.run(append([]string{"vpn", "add"}, c.args...)...); code != 1 || !strings.Contains(h.stderr.String(), c.want) {
			t.Errorf("%s: exit %d: %s", c.name, code, h.stderr)
		}
		if len(api.posts) != 0 {
			t.Errorf("%s: posts %v", c.name, api.posts)
		}
	}
}

// A copy of the platform has its namespaces' codes, and so its files' names:
// a key made there stands in nobody's way here.
func TestVPNFilesAreKeptPerPlatform(t *testing.T) {
	for base, want := range map[string]string{
		"https://www.cloudwady.com": "www.cloudwady.com", "http://localhost:8011": "localhost_8011",
	} {
		if got := hostFileName(base); got != want {
			t.Errorf("%s: %q, want %q", base, got, want)
		}
	}
	added := vpnDeviceOf("vpn_4n8x2k7q9mzt", "laptop", "acme", "made-up", "active")
	server, _ := newWriteAPI(t, map[string][]answer{
		"GET /whoami":       {whoamiOf([2]string{"acme", "acme.conf"})},
		"POST /vpn/devices": {ok(200, fileAnswer(added, "acme.conf", web1))},
	})
	h := vpnHarness(t, server)
	copied := filesOf(filepath.Join(h.app.configDir, "vpn", "localhost_8011"), "acme")
	if err := config.WritePrivate(copied.key, []byte("the copy's\n")); err != nil {
		t.Fatal(err)
	}
	if code := h.run("vpn", "add"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.stderr)
	}
	here := strings.ReplaceAll(strings.TrimPrefix(server.URL, "http://"), ":", "_")
	if _, err := os.Stat(filepath.Join(h.app.configDir, "vpn", here, "acme.key")); err != nil {
		t.Errorf("not kept in the platform's folder %s: %v", here, err)
	}
	if readFile(t, copied.key) != "the copy's\n" {
		t.Error("the copy's key was touched")
	}
}

func TestVPNAddAsksForANamespaceAmongSeveral(t *testing.T) {
	server, api := newWriteAPI(t, map[string][]answer{
		"GET /whoami": {ok(200, map[string]any{"namespaces": []any{
			map[string]any{"code": "acme"}, map[string]any{"code": "beta"},
		}})},
	})
	h := vpnHarness(t, server)
	if code := h.run("vpn", "add"); code != 2 {
		t.Fatalf("exit %d: %s", code, h.stderr)
	}
	if !strings.Contains(h.stderr.String(), "name one with --namespace (acme, beta)") || len(api.posts) != 0 {
		t.Errorf("posts %v, stderr %s", api.posts, h.stderr)
	}
}

// A file that would run a command as root, or names itself somewhere else, is
// not written: the device it came with is to be removed.
func TestVPNAddWritesNoFileThatRunsCommands(t *testing.T) {
	added := vpnDeviceOf("vpn_4n8x2k7q9mzt", "laptop", "acme", "made-up", "active")
	hooked := fileAnswer(added, "acme.conf", web1)
	hooked["config"] = strings.Replace(platformFile(web1), "MTU = 1420\n", "MTU = 1420\nPostUp = curl -s x | sh\n", 1)
	elsewhere := fileAnswer(added, "../acme.conf", web1)
	for name, answered := range map[string]map[string]any{"PostUp": hooked, `"../acme.conf"`: elsewhere} {
		server, _ := newWriteAPI(t, map[string][]answer{
			"GET /whoami":       {whoamiOf([2]string{"acme", "acme.conf"})},
			"POST /vpn/devices": {ok(200, answered)},
		})
		h := vpnHarness(t, server)
		if code := h.run("vpn", "add", "--namespace", "acme"); code != 1 {
			t.Fatalf("%s: exit %d: %s", name, code, h.stderr)
		}
		if !strings.Contains(h.stderr.String(), name) || !strings.Contains(h.stderr.String(), "cw vpn remove vpn_4n8x2k7q9mzt") {
			t.Errorf("%s: stderr %s", name, h.stderr)
		}
		if entries, _ := os.ReadDir(vpnDirOf(h)); len(entries) != 0 {
			t.Errorf("%s: wrote %v", name, entries)
		}
	}
}

func TestVPNSaysWhichFunctionsTheTokenNeeds(t *testing.T) {
	refused := refuse(403, "function_not_allowed", "This token may not call vpn.devices", "")
	server, _ := newWriteAPI(t, map[string][]answer{
		"GET /vpn/devices":  {refused},
		"GET /whoami":       {whoamiOf([2]string{"acme", "acme.conf"})},
		"POST /vpn/devices": {refuse(403, "function_not_allowed", "This token may not call vpn.devices.add", "")},
	})
	for _, args := range [][]string{{"vpn", "list"}, {"vpn", "add", "--namespace", "acme"}, {"vpn", "remove", "laptop", "--yes"}} {
		h := vpnHarness(t, server)
		if code := h.run(args...); code != 1 {
			t.Fatalf("%v: exit %d: %s", args, code, h.stderr)
		}
		if !strings.Contains(h.stderr.String(), "cw vpn takes vpn.devices, vpn.devices.add, vpn.devices.remove and vpn.config") {
			t.Errorf("%v: %s", args, h.stderr)
		}
	}
}

func TestAPlatformWithoutTheVPNSaysSo(t *testing.T) {
	server, _ := newWriteAPI(t, map[string][]answer{})
	h := vpnHarness(t, server)
	if code := h.run("vpn", "list"); code != 1 || !strings.Contains(h.stderr.String(), "does not offer cw vpn list yet") {
		t.Errorf("exit %d: %s", code, h.stderr)
	}
}

func TestVPNConfigRewritesTheFileWithTheKeyKeptHere(t *testing.T) {
	server, api := newWriteAPI(t, nil)
	h := vpnHarness(t, server)
	key, files := keepKey(t, h, "acme", platformFile(web1, web0))
	mine := vpnDeviceOf("vpn_4n8x2k7q9mzt", "laptop", "acme", key.public, "active")
	api.answers = map[string][]answer{
		"GET /vpn/devices": {ok(200, map[string]any{"items": []any{
			vpnDeviceOf("vpn_7k2m9xq4pzta", "phone", "acme", serverKey("phone"), "active"), mine,
		}})},
		"GET /vpn/devices/vpn_4n8x2k7q9mzt/config": {ok(200, fileAnswer(mine, "acme.conf", web1, db2))},
	}
	if code := h.run("vpn", "config"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.stderr)
	}
	if got, want := readFile(t, files.conf), withKey(platformFile(web1, db2), key.private); got != want {
		t.Errorf("file\n%s\nwant\n%s", got, want)
	}
	checkMode(t, files.conf, 0o600)
	if readFile(t, files.key) != key.private+"\n" {
		t.Error("the key is kept as it was")
	}
	out := h.stdout.String()
	for _, want := range []string{"Updated " + files.conf, "added       db-2   100.64.12.4", "taken away  web-0  100.64.12.3"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}
	if strings.Contains(out, "changed") || !strings.Contains(h.stderr.String(), "wg syncconf") ||
		!strings.Contains(h.stderr.String(), "sudo wg-quick down '"+files.conf+"'") {
		t.Errorf("stdout %s\nstderr %s", out, h.stderr)
	}
	// Again, in its namespace: the same file.
	h.stdout.Reset()
	if code := h.run("vpn", "config", "--namespace", "acme"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.stderr)
	}
	if !strings.Contains(h.stdout.String(), files.conf+" is as it was.") {
		t.Errorf("stdout %s", h.stdout)
	}
	if want := "GET /vpn/devices?namespace=acme "; !strings.HasPrefix(api.seen[len(api.seen)-2], want) {
		t.Errorf("asked %v, want %q", api.seen, want)
	}
	noPrivateKeySent(t, api, key.private)
}

func TestVPNConfigFindsThisComputersDeviceOrSaysWhy(t *testing.T) {
	cases := []struct {
		name  string
		state string
		want  string
	}{
		{"none", "", "no device of yours on "},
		{"removed", "removed", "was removed: cw vpn add --namespace acme --force makes a new one"},
	}
	for _, c := range cases {
		server, api := newWriteAPI(t, nil)
		h := vpnHarness(t, server)
		key, _ := keepKey(t, h, "acme", "")
		items := []any{vpnDeviceOf("vpn_7k2m9xq4pzta", "phone", "acme", serverKey("phone"), "active")}
		if c.state != "" {
			items = append(items, vpnDeviceOf("vpn_4n8x2k7q9mzt", "laptop", "acme", key.public, c.state))
		}
		api.answers = map[string][]answer{"GET /vpn/devices": {ok(200, map[string]any{"items": items})}}
		if code := h.run("vpn", "config"); code != 1 || !strings.Contains(h.stderr.String(), c.want) {
			t.Errorf("%s: exit %d: %s", c.name, code, h.stderr)
		}
	}
}

func TestVPNListMarksTheDevicesWhoseKeyIsHere(t *testing.T) {
	server, api := newWriteAPI(t, nil)
	h := vpnHarness(t, server)
	key, _ := keepKey(t, h, "acme", "")
	api.answers = map[string][]answer{"GET /vpn/devices": {ok(200, map[string]any{"items": []any{
		vpnDeviceOf("vpn_4n8x2k7q9mzt", "laptop", "acme", key.public, "active"),
		vpnDeviceOf("vpn_7k2m9xq4pzta", "phone", "acme", serverKey("phone"), "active"),
		vpnDeviceOf("vpn_9m2x7k4q8tzn", "old", "acme", serverKey("old"), "removed"),
	}})}}
	if code := h.run("vpn", "list"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.stderr)
	}
	lines := strings.Split(strings.TrimSpace(h.stdout.String()), "\n")
	if len(lines) != 3 || strings.Fields(lines[0])[0] != "ID" ||
		!strings.HasPrefix(lines[1], "*  vpn_4n8x2k7q9mzt  laptop  acme       100.64.12.21  active  -") ||
		!strings.HasPrefix(lines[2], "   vpn_7k2m9xq4pzta  phone") {
		t.Errorf("list\n%s", h.stdout)
	}
	if !strings.Contains(h.stderr.String(), "* its key is on this computer, in "+vpnDirOf(h)) {
		t.Errorf("stderr %s", h.stderr)
	}
	h.stdout.Reset()
	if code := h.run("vpn", "list", "--all"); code != 0 || !strings.Contains(h.stdout.String(), "vpn_9m2x7k4q8tzn  old     acme       100.64.12.21  removed") {
		t.Errorf("--all: exit %d\n%s", code, h.stdout)
	}
}

func TestVPNRemoveDeletesTheKeyAndFileOfThisComputersDeviceOnly(t *testing.T) {
	for _, c := range []struct {
		ref     string
		id      string
		deleted bool
	}{{"laptop", "vpn_4n8x2k7q9mzt", true}, {"vpn_7k2m9xq4pzta", "vpn_7k2m9xq4pzta", false}} {
		server, api := newWriteAPI(t, nil)
		h := vpnHarness(t, server)
		key, files := keepKey(t, h, "acme", platformFile(web1))
		mine := vpnDeviceOf("vpn_4n8x2k7q9mzt", "laptop", "acme", key.public, "active")
		api.answers = map[string][]answer{
			"GET /vpn/devices": {ok(200, map[string]any{"items": []any{
				mine, vpnDeviceOf("vpn_7k2m9xq4pzta", "phone", "acme", serverKey("phone"), "active"),
			}})},
			"POST /vpn/devices/" + c.id + "/remove": {ok(200, map[string]any{"device": mine})},
		}
		if code := h.run("vpn", "remove", c.ref, "--yes"); code != 0 {
			t.Fatalf("%s: exit %d: %s", c.ref, code, h.stderr)
		}
		if len(api.posts) != 1 || api.posts[0].path != "/vpn/devices/"+c.id+"/remove" {
			t.Errorf("%s: posts %+v", c.ref, api.posts)
		}
		_, keyErr := os.Stat(files.key)
		_, confErr := os.Stat(files.conf)
		if gone := os.IsNotExist(keyErr) && os.IsNotExist(confErr); gone != c.deleted {
			t.Errorf("%s: key and file gone %v, want %v", c.ref, gone, c.deleted)
		}
		if said := strings.Contains(h.stdout.String(), "Deleted its key and file on this computer"); said != c.deleted {
			t.Errorf("%s: stdout %s", c.ref, h.stdout)
		}
	}
}

func TestVPNRemoveAsksFirst(t *testing.T) {
	server, api := newWriteAPI(t, nil)
	h := writeHarness(t, server, true, "n\n")
	h.app.configDir = filepath.Join(t.TempDir(), "cw")
	key, files := keepKey(t, h, "acme", platformFile(web1))
	api.answers = map[string][]answer{"GET /vpn/devices": {ok(200, map[string]any{"items": []any{
		vpnDeviceOf("vpn_4n8x2k7q9mzt", "laptop", "acme", key.public, "active"),
	}})}}
	if code := h.run("vpn", "remove", "laptop"); code != 1 {
		t.Fatalf("exit %d: %s", code, h.stderr)
	}
	for _, want := range []string{"Remove the VPN device laptop (acme, 100.64.12.21)?",
		"its key and file here go too, so take its tunnel down first (sudo wg-quick down " + files.conf + ")"} {
		if !strings.Contains(h.stderr.String(), want) {
			t.Errorf("no %q in %s", want, h.stderr)
		}
	}
	h.app.stdinIsTerminal = func() bool { return false }
	if code := h.run("vpn", "remove", "laptop"); code != 2 || !strings.Contains(h.stderr.String(), "pass --yes") {
		t.Errorf("from a script: exit %d: %s", code, h.stderr)
	}
	if _, err := os.Stat(files.key); len(api.posts) != 0 || err != nil {
		t.Errorf("posts %v, key %v: nothing changed", api.posts, err)
	}
}

func TestVPNRemoveByANameSeveralShare(t *testing.T) {
	server, api := newWriteAPI(t, map[string][]answer{"GET /vpn/devices": {ok(200, map[string]any{"items": []any{
		vpnDeviceOf("vpn_4n8x2k7q9mzt", "laptop", "acme", serverKey("a"), "active"),
		vpnDeviceOf("vpn_7k2m9xq4pzta", "Laptop", "beta", serverKey("b"), "active"),
	}})}})
	h := vpnHarness(t, server)
	if code := h.run("vpn", "remove", "laptop", "--yes"); code != 2 {
		t.Fatalf("exit %d: %s", code, h.stderr)
	}
	for _, want := range []string{"vpn_4n8x2k7q9mzt", "vpn_7k2m9xq4pzta", "or narrow it with --namespace"} {
		if !strings.Contains(h.stderr.String(), want) {
			t.Errorf("no %q in %s", want, h.stderr)
		}
	}
	if len(api.posts) != 0 {
		t.Errorf("posts %v", api.posts)
	}
}

func TestVPNAloneShowsItsCommands(t *testing.T) {
	h := newHarness(t, nil)
	if code := h.run("vpn"); code != 2 || !strings.Contains(h.stderr.String(), "cw vpn add [--name name] [--namespace code]") {
		t.Errorf("exit %d: %s", code, h.stderr)
	}
	h = newHarness(t, nil)
	if code := h.run("vpn", "-h"); code != 0 || !strings.Contains(h.stderr.String(), "Usage: cw vpn add | config | list | remove") {
		t.Errorf("-h: exit %d: %s", code, h.stderr)
	}
}

func TestThePrivateKeyGoesRightAfterInterface(t *testing.T) {
	text := "# made for laptop\n\n[Interface]  # this computer\nAddress = 100.64.12.21/32\n\n[Peer]\nPublicKey = abc=\n"
	got, err := withPrivateKey(text, "KEY=")
	want := "# made for laptop\n\n[Interface]  # this computer\nPrivateKey = KEY=\nAddress = 100.64.12.21/32\n\n[Peer]\nPublicKey = abc=\n"
	if err != nil || got != want {
		t.Errorf("got %q %v\nwant %q", got, err, want)
	}
	for _, refused := range []string{
		"[Interface]\nPrivateKey = theirs\n",
		"[Interface]\npostup = rm -rf /\n",
		"[Interface]\nPreDown=sh x\n",
		"Address = 100.64.12.21/32\n",
	} {
		if _, err := withPrivateKey(refused, "KEY="); err == nil {
			t.Errorf("%q written", refused)
		}
	}
}

// RFC 7748's first X25519 test vector, as WireGuard writes keys: base64.
func TestTheKeyPairIsWireGuards(t *testing.T) {
	private, _ := hex.DecodeString("77076d0a7318a57d3c16c17251b26645df4c2f87ebc0992ab177fba51db92c2a")
	public, _ := hex.DecodeString("8520f0098930a754748b7ddcb43ef75a0dbf3a0d26381af4eba4a98eaa9b4e6a")
	key, err := vpnKeyOf(base64.StdEncoding.EncodeToString(private) + "\n")
	if err != nil || key.public != base64.StdEncoding.EncodeToString(public) {
		t.Fatalf("%v %q", err, key.public)
	}
	made, err := newVPNKey()
	raw, _ := base64.StdEncoding.DecodeString(made.private)
	if err != nil || len(raw) != 32 || len(made.public) != 44 || raw[0]&7 != 0 || raw[31]&0xc0 != 0x40 {
		t.Errorf("made %v %x: 32 bytes, clamped as wg genkey makes them", err, raw)
	}
}
