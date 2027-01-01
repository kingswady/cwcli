package commands

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/kingswady/cwcli/internal/config"
	"github.com/kingswady/cwcli/internal/output"
	"github.com/kingswady/cwcli/internal/platform"
)

// cw vpn puts this computer on a namespace's VPN: WireGuard runs on each of the
// namespace's servers, and here one file per namespace lists the servers its
// person may sign in to. The key pair is made here; the platform keeps the
// public half, and cw never sends the private one. Bringing the tunnel up stays
// with wg-quick or the WireGuard app. The platform's side, in
// deployment_workflow: docs/specs/server-vpn.md.

// vpnFunctions are the token's functions cw vpn calls.
const vpnFunctions = "vpn.devices, vpn.devices.add, vpn.devices.remove and vpn.config"

// tunnelName is a name wg-quick takes for a file: the interface it makes.
var tunnelName = regexp.MustCompile(`^[A-Za-z0-9_=+.-]{1,15}$`)

const vpnAbout = `Usage: cw vpn add | config | list | remove [flags]

Puts this computer on a namespace's VPN: WireGuard runs on each of the namespace's servers, and
this computer keeps one file per namespace listing the servers you may sign in to, each at its VPN
address, in vpn/<platform>/ in cw's folder. The key pair is made here; the platform keeps its
public half only. cw writes the file; bringing the tunnel up stays with wg-quick or the WireGuard app.

  cw vpn add [--name name] [--namespace code]   add this computer, and write its key and file
  cw vpn config [--namespace code]              fetch its file again: servers added or taken away
  cw vpn list [--all]                           your devices; * marks the ones whose key is here
  cw vpn remove <device> [--yes]                take a device off the VPN

The token needs whoami, ` + vpnFunctions + `
ticked in My Settings → API Tokens. Run "cw vpn <command> -h" for its flags.
`

type vpnDevice struct {
	ID        recordRef `json:"id"`
	Name      string    `json:"name"`
	Namespace string    `json:"namespace"`
	Address   string    `json:"address"`
	PublicKey string    `json:"public_key"`
	State     string    `json:"state"`
	LastSeen  string    `json:"last_seen"`
}

func (d vpnDevice) active() bool { return d.State == "active" }

type vpnServer struct {
	ID      recordRef `json:"id"`
	Name    string    `json:"name"`
	Address string    `json:"address"`
}

// vpnFile is the platform's answer for a device's file: the file without its
// private key, named after the tunnel it makes.
type vpnFile struct {
	Device   vpnDevice   `json:"device"`
	Config   string      `json:"config"`
	Filename string      `json:"filename"`
	Servers  []vpnServer `json:"servers"`
}

func (a *App) vpn(args []string) error {
	if len(args) > 0 {
		switch args[0] {
		case "add":
			return a.vpnAdd(args[1:])
		case "config":
			return a.vpnConfig(args[1:])
		case "list":
			return a.vpnList(args[1:])
		case "remove":
			return a.vpnRemove(args[1:])
		}
	}
	fs := a.newFlags("vpn")
	fs.Usage = func() { fmt.Fprint(a.stderr, vpnAbout) }
	positional, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	fs.Usage()
	if len(positional) > 0 {
		return usagef("cw vpn has no %q: add, config, list or remove", positional[0])
	}
	return usagef("say what to do: cw vpn add, config, list or remove")
}

func (a *App) vpnAdd(args []string) error {
	fs := a.newFlags("vpn add")
	name := fs.String("name", "", "the device's name in your lists (default: this computer's name)")
	namespace := fs.String("namespace", "", "the namespace whose servers it reaches, by code (default: the token's only one)")
	force := fs.Bool("force", false, "replace a key this computer keeps where the namespace's goes, with a new key and device")
	asJSON := fs.Bool("json", false, "print the platform's answer as JSON (it holds no private key)")
	fs.Usage = func() {
		fmt.Fprint(a.stderr, "Usage: cw vpn add [--name name] [--namespace code] [--force] [--json]\n\n"+
			"Adds this computer to the namespace's VPN: cw makes a WireGuard key pair here, sends the public\n"+
			"half, and writes the private one and the namespace's file, readable by you only, into\n"+
			"vpn/<platform>/ in cw's folder: one folder per platform, so a copy's keys never mix with the\n"+
			"platform's. The file is named as whoami says, for the tunnel it makes, and lists the\n"+
			"namespace's servers you may sign in to, each at its VPN address; they take the device within\n"+
			"a few minutes. Bring it up with sudo wg-quick up <file>, or import the file into the WireGuard\n"+
			"app: cw runs no tunnel itself. Once this computer keeps a key where the namespace's goes, cw\n"+
			"refuses a second one unless --force; the device of the key it replaces stays until you remove\n"+
			"it (cw vpn remove).\n\n"+
			"Without --namespace, the token's only namespace. The token needs whoami (it names the file)\n"+
			"and vpn.devices.add ticked.\n\nFlags:\n")
		fs.PrintDefaults()
	}
	positional, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if len(positional) > 0 {
		fs.Usage()
		return usagef("unexpected arguments: %s", strings.Join(positional, " "))
	}
	device := strings.TrimSpace(*name)
	if device == "" {
		device = a.computerName()
	}
	if device == "" {
		return usagef("cw cannot read this computer's name: give the device one with --name")
	}
	c, err := a.client()
	if err != nil {
		return err
	}
	dir, err := a.vpnDir(c.Base)
	if err != nil {
		return err
	}
	code, tunnel, err := a.vpnNamespace(c, *namespace)
	if err != nil {
		return err
	}
	if err := keptAlready(filesOf(dir, tunnel), code, *force); err != nil {
		return err
	}
	key, err := newVPNKey()
	if err != nil {
		return err
	}
	raw, _, err := a.postWrite(c, "/vpn/devices", map[string]any{"public_key": key.public, "name": device, "namespace": code})
	if err != nil {
		return vpnRefusal(c, "cw vpn add", err, true)
	}
	var answer vpnFile
	if err := platform.Decode(raw, &answer); err != nil {
		return err
	}
	files, replaced, err := a.keepTunnel(c, dir, answer, key, tunnel)
	if err != nil {
		id := answer.Device.ID
		return fmt.Errorf("%w\nThe device %s was added, but this computer does not hold its key: remove it with cw vpn remove %s", err, id, id)
	}
	if replaced {
		fmt.Fprintf(a.stderr, "cw: replaced the key in %s; the device it was made for stays until you remove it (cw vpn list)\n", files.key)
	}
	if *asJSON {
		return output.WriteJSON(a.stdout, raw)
	}
	d := answer.Device
	fmt.Fprintf(a.stdout, "Added %s to %s, at %s.\n", output.Text(d.Name), output.Text(d.Namespace), output.Text(d.Address))
	a.printReach(answer)
	fmt.Fprintf(a.stdout, "Its file: %s (its key beside it, both readable by you only)\n", files.conf)
	fmt.Fprintf(a.stderr, "Bring it up: sudo wg-quick up %s — or import the file into the WireGuard app. "+
		"Its servers take it within a few minutes.\n", shellQuote(files.conf))
	return nil
}

// vpnNamespace is the namespace a device is added to, the one named or else
// the token's only one, and the tunnel its file is named for: whoami says both.
func (a *App) vpnNamespace(c *platform.Client, named string) (code, tunnel string, err error) {
	me, err := identity(context.Background(), c)
	if functionNotAllowed(err) {
		return "", "", errors.New("cw vpn add needs whoami ticked in My Settings → API Tokens: it names the namespace's file")
	}
	if err != nil {
		return "", "", err
	}
	codes := make([]string, 0, len(me.Namespaces))
	at := -1
	for i, ns := range me.Namespaces {
		codes = append(codes, plainLine(ns.Code))
		if named != "" && ns.Code == named {
			at = i
		}
	}
	switch {
	case named != "" && at < 0:
		return "", "", fmt.Errorf("this token has no namespace %q: cw namespaces lists their codes", plainLine(named))
	case named == "" && len(codes) == 0:
		return "", "", errors.New("this token reaches no namespace")
	case named == "" && len(codes) > 1:
		return "", "", usagef("this token reaches several namespaces: name one with --namespace (%s)", strings.Join(codes, ", "))
	case named == "":
		at = 0
	}
	file := me.Namespaces[at].VPNFile
	if file == "" {
		return "", "", fmt.Errorf("%s does not name the VPN's file yet — it needs a newer platform version", c.Base)
	}
	tunnel, err = fileTunnel(c, file)
	return codes[at], tunnel, err
}

// keptAlready refuses a new key where this computer keeps one, unless forced.
func keptAlready(files tunnelFiles, code string, force bool) error {
	_, err := os.Lstat(files.key)
	if errors.Is(err, fs.ErrNotExist) || err == nil && force {
		return nil
	}
	if err != nil {
		return err
	}
	return fmt.Errorf("this computer keeps a VPN key in %s already, where %s's goes: cw vpn config fetches its file "+
		"again; --force replaces it with a new key and device", files.key, code)
}

// keepTunnel writes the new key and its file for tunnel, the name whoami gave
// and cw checked, and says whether a key was there. An answer that names the
// file otherwise is not written.
func (a *App) keepTunnel(c *platform.Client, dir string, answer vpnFile, key vpnKey, tunnel string) (tunnelFiles, bool, error) {
	name, err := fileTunnel(c, answer.Filename)
	if err != nil {
		return tunnelFiles{}, false, err
	}
	if name != tunnel {
		return tunnelFiles{}, false, fmt.Errorf("%s named the file %s.conf, not %s.conf as whoami said: cw did not write it",
			c.Base, name, tunnel)
	}
	text, err := withPrivateKey(answer.Config, key.private)
	if err != nil {
		return tunnelFiles{}, false, err
	}
	files := filesOf(dir, name)
	_, there := os.Lstat(files.key)
	if err := config.WritePrivate(files.key, []byte(key.private+"\n")); err != nil {
		return tunnelFiles{}, false, err
	}
	return files, there == nil, config.WritePrivate(files.conf, []byte(text))
}

// printReach lists the servers a file reaches, each at its VPN address.
func (a *App) printReach(answer vpnFile) {
	switch len(answer.Servers) {
	case 0:
		fmt.Fprintf(a.stdout, "It reaches no server yet: none of %s's servers you may sign in to runs the VPN. "+
			"cw vpn config fetches the file again once one does.\n", output.Text(answer.Device.Namespace))
		return
	case 1:
		fmt.Fprintln(a.stdout, "It reaches 1 server:")
	default:
		fmt.Fprintf(a.stdout, "It reaches %d servers:\n", len(answer.Servers))
	}
	rows := make([][]string, 0, len(answer.Servers))
	for _, server := range answer.Servers {
		rows = append(rows, []string{"  " + output.Text(server.Name), output.Text(server.Address)})
	}
	_ = output.WriteTable(a.stdout, nil, rows)
}

func (a *App) vpnConfig(args []string) error {
	fs := a.newFlags("vpn config")
	namespace := fs.String("namespace", "", "the namespace whose file to fetch (default: the one this computer has a device in)")
	asJSON := fs.Bool("json", false, "print the platform's answer as JSON (it holds no private key)")
	fs.Usage = func() {
		fmt.Fprint(a.stderr, "Usage: cw vpn config [--namespace code] [--json]\n\n"+
			"Fetches the file of this computer's device in the namespace as it is now, and writes it again\n"+
			"with the key this computer keeps: a server added to the namespace, or one you may sign in to\n"+
			"now, changes it. It says which servers it adds or takes away; a tunnel that is up keeps the\n"+
			"old ones until you restart it or apply the file with wg syncconf. The private key is never\n"+
			"sent. The device is the one whose key is here, found among your devices (vpn.devices).\n\n"+
			"Flags:\n")
		fs.PrintDefaults()
	}
	positional, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if len(positional) > 0 {
		fs.Usage()
		return usagef("unexpected arguments: %s", strings.Join(positional, " "))
	}
	c, err := a.client()
	if err != nil {
		return err
	}
	dir, err := a.vpnDir(c.Base)
	if err != nil {
		return err
	}
	keys, err := localKeys(dir)
	if err != nil {
		return err
	}
	if len(keys) == 0 {
		return fmt.Errorf("this computer keeps no VPN key for %s: add it with cw vpn add", hostOf(c.Base))
	}
	devices, _, err := a.vpnDevices(c, *namespace, "cw vpn config")
	if err != nil {
		return err
	}
	device, local, err := deviceHere(c, devices, keys, *namespace)
	if err != nil {
		return err
	}
	raw, err := c.Get("/vpn/devices/"+device.ID.String()+"/config", nil)
	if err != nil {
		return vpnRefusal(c, "cw vpn config", err, false)
	}
	var answer vpnFile
	if err := platform.Decode(raw, &answer); err != nil {
		return err
	}
	name, err := fileTunnel(c, answer.Filename)
	if err != nil {
		return err
	}
	if name != local.files.name {
		return fmt.Errorf("%s names this file %s.conf now, and this computer keeps it as %s: cw vpn add --namespace %s --force makes it anew",
			c.Base, name, local.files.conf, plainLine(device.Namespace))
	}
	text, err := withPrivateKey(answer.Config, local.key.private)
	if err != nil {
		return err
	}
	before, readErr := os.ReadFile(local.files.conf)
	if err := config.WritePrivate(local.files.conf, []byte(text)); err != nil {
		return err
	}
	if *asJSON {
		return output.WriteJSON(a.stdout, raw)
	}
	switch {
	case readErr != nil:
		fmt.Fprintf(a.stdout, "Wrote %s.\n", local.files.conf)
	case string(before) == text:
		fmt.Fprintf(a.stdout, "%s is as it was.\n", local.files.conf)
		a.printReach(answer)
		return nil
	default:
		fmt.Fprintf(a.stdout, "Updated %s.\n", local.files.conf)
		if changes := peerChanges(peersOf(string(before)), peersOf(text), answer.Servers); len(changes) > 0 {
			_ = output.WriteTable(a.stdout, nil, changes)
		}
	}
	a.printReach(answer)
	quoted := shellQuote(local.files.conf)
	fmt.Fprintf(a.stderr, "A tunnel that is up keeps the old file until you restart it (sudo wg-quick down %s && sudo wg-quick up %s) "+
		"or apply it with wg syncconf; in the WireGuard app, import the file again.\n", quoted, quoted)
	return nil
}

// deviceHere is this computer's device: the one of devices whose key is kept here.
func deviceHere(c *platform.Client, devices []vpnDevice, keys map[string]localKey, namespace string) (vpnDevice, localKey, error) {
	var active, removed []vpnDevice
	for _, device := range devices {
		if _, here := keys[device.PublicKey]; !here {
			continue
		}
		if device.active() {
			active = append(active, device)
		} else {
			removed = append(removed, device)
		}
	}
	in := ""
	if namespace != "" {
		in = " in " + plainLine(namespace)
	}
	switch {
	case len(active) == 1:
		return active[0], keys[active[0].PublicKey], nil
	case len(active) > 1:
		var codes []string
		for _, device := range active {
			codes = append(codes, plainLine(device.Namespace))
		}
		return vpnDevice{}, localKey{}, usagef("this computer has devices in several namespaces: name one with --namespace (%s)",
			strings.Join(codes, ", "))
	case len(removed) > 0:
		d := removed[0]
		return vpnDevice{}, localKey{}, fmt.Errorf("this computer's device %s in %s (%s) was removed: cw vpn add --namespace %s --force makes a new one",
			plainLine(d.Name), plainLine(d.Namespace), d.ID, plainLine(d.Namespace))
	}
	return vpnDevice{}, localKey{}, fmt.Errorf("no device of yours%s on %s has its key on this computer: add it with cw vpn add",
		in, hostOf(c.Base))
}

func (a *App) vpnList(args []string) error {
	fs := a.newFlags("vpn list")
	namespace := fs.String("namespace", "", "only this namespace (code or id)")
	all := fs.Bool("all", false, "include removed devices")
	asJSON := fs.Bool("json", false, "print the API response as JSON")
	colorMode := fs.String("color", "auto", "auto (in a terminal, unless NO_COLOR is set), always or never")
	fs.Usage = func() {
		fmt.Fprint(a.stderr, "Usage: cw vpn list [--namespace code] [--all] [--json]\n\n"+
			"Your VPN devices, in every namespace of the token: * marks the ones whose key is on this\n"+
			"computer. LAST SEEN is the latest handshake any server reported. Removed devices only with\n"+
			"--all. The token needs vpn.devices ticked.\n\nFlags:\n")
		fs.PrintDefaults()
	}
	positional, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if len(positional) > 0 {
		fs.Usage()
		return usagef("unexpected arguments: %s", strings.Join(positional, " "))
	}
	color, err := a.useColor(*colorMode, *asJSON)
	if err != nil {
		return err
	}
	c, err := a.client()
	if err != nil {
		return err
	}
	devices, raw, err := a.vpnDevices(c, *namespace, "cw vpn list")
	if err != nil {
		return err
	}
	if *asJSON {
		return output.WriteJSON(a.stdout, raw)
	}
	keys := a.keysHere(c.Base)
	var shown []vpnDevice
	for _, device := range devices {
		if *all || device.active() {
			shown = append(shown, device)
		}
	}
	if len(shown) == 0 {
		if hidden := len(devices); hidden > 0 {
			fmt.Fprintf(a.stderr, "No VPN devices in use (--all shows the %d removed).\n", hidden)
		} else {
			fmt.Fprintln(a.stderr, "No VPN devices. Add this computer: cw vpn add")
		}
		return nil
	}
	out := output.Table{Color: color}
	marked := slices.ContainsFunc(shown, func(d vpnDevice) bool { _, here := keys[d.PublicKey]; return here })
	headers := []string{"ID", "NAME", "NAMESPACE", "ADDRESS", "STATE", "LAST SEEN"}
	if marked {
		headers = append([]string{""}, headers...)
	}
	rows := make([][]string, 0, len(shown))
	for _, d := range shown {
		row := []string{
			output.Text(d.ID.String()), output.Text(d.Name), output.Text(d.Namespace), output.Text(d.Address),
			out.Cell("state", output.Text(d.State)), output.Ago(d.LastSeen),
		}
		if marked {
			mark := ""
			if _, here := keys[d.PublicKey]; here {
				mark = "*"
			}
			row = append([]string{mark}, row...)
		}
		rows = append(rows, row)
	}
	if err := output.WriteTable(a.stdout, out.Headers(headers), rows); err != nil {
		return err
	}
	if marked {
		dir, _ := a.vpnDir(c.Base)
		fmt.Fprintf(a.stderr, "\n* its key is on this computer, in %s\n", dir)
	}
	return nil
}

func (a *App) vpnRemove(args []string) error {
	fs := a.newFlags("vpn remove")
	yes := fs.Bool("yes", false, "do it without asking (needed from a script)")
	namespace := fs.String("namespace", "", "look the device up in this namespace only")
	asJSON := fs.Bool("json", false, "print the platform's answer as JSON")
	fs.Usage = func() {
		fmt.Fprint(a.stderr, "Usage: cw vpn remove <device> [--namespace code] [--yes] [--json]\n\n"+
			"Takes one of your devices off the VPN, named by its id or its name (cw vpn list): every server\n"+
			"of its namespace drops it within a few minutes. When it is this computer's, its key and file\n"+
			"here are deleted too, so take its tunnel down first. It asks first; from a script, --yes.\n"+
			"The token needs vpn.devices and vpn.devices.remove ticked.\n\nFlags:\n")
		fs.PrintDefaults()
	}
	positional, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if len(positional) != 1 {
		fs.Usage()
		return usagef("name one device: cw vpn remove <id|name>")
	}
	c, err := a.client()
	if err != nil {
		return err
	}
	devices, _, err := a.vpnDevices(c, *namespace, "cw vpn remove")
	if err != nil {
		return err
	}
	device, err := a.pickDevice(devices, positional[0], *namespace)
	if err != nil {
		return err
	}
	local, here := a.keysHere(c.Base)[device.PublicKey]
	action := fmt.Sprintf("Remove the VPN device %s (%s, %s)", plainLine(device.Name), plainLine(device.Namespace), plainLine(device.Address))
	note := ""
	if here {
		note = fmt.Sprintf("It is this computer's: its key and file here go too, so take its tunnel down first (sudo wg-quick down %s).",
			shellQuote(local.files.conf))
	}
	if err := a.confirm(&writeFlags{yes: *yes}, action, note, subject{}); err != nil {
		return err
	}
	raw, _, err := a.postWrite(c, "/vpn/devices/"+device.ID.String()+"/remove", map[string]any{})
	if err != nil {
		return vpnRefusal(c, "cw vpn remove", err, true)
	}
	var deleted error
	if here {
		deleted = forgetTunnel(local.files)
	}
	said := a.stdout
	if *asJSON {
		if err := output.WriteJSON(a.stdout, raw); err != nil {
			return err
		}
		said = a.stderr
	} else {
		fmt.Fprintf(a.stdout, "Removed %s (%s): its servers drop it within a few minutes.\n", plainLine(device.Name), plainLine(device.Namespace))
	}
	if here && deleted == nil {
		fmt.Fprintf(said, "Deleted its key and file on this computer: %s, %s\n", local.files.key, local.files.conf)
	}
	return deleted
}

// pickDevice is the device ref names among devices: its id, else its name
// (any case) among the ones in use.
func (a *App) pickDevice(devices []vpnDevice, ref, namespace string) (vpnDevice, error) {
	var named []vpnDevice
	for _, device := range devices {
		if device.ID.String() == ref {
			if !device.active() {
				return vpnDevice{}, fmt.Errorf("%s (%s) was removed already", plainLine(device.Name), ref)
			}
			return device, nil
		}
		if device.active() && strings.EqualFold(device.Name, ref) {
			named = append(named, device)
		}
	}
	in := ""
	if namespace != "" {
		in = " in " + plainLine(namespace)
	}
	switch len(named) {
	case 0:
		return vpnDevice{}, fmt.Errorf("no device of yours in use%s is %q (cw vpn list names them)", in, plainLine(ref))
	case 1:
		return named[0], nil
	}
	fmt.Fprintf(a.stderr, "%d of your devices are named %q%s:\n\n", len(named), plainLine(ref), in)
	rows := make([][]string, 0, len(named))
	for _, d := range named {
		rows = append(rows, []string{output.Text(d.ID.String()), output.Text(d.Name), output.Text(d.Namespace), output.Text(d.Address)})
	}
	if err := output.WriteTable(a.stderr, []string{"ID", "NAME", "NAMESPACE", "ADDRESS"}, rows); err != nil {
		return vpnDevice{}, err
	}
	fmt.Fprintln(a.stderr)
	if namespace == "" {
		return vpnDevice{}, usagef("use one of these ids instead of %q, or narrow it with --namespace", plainLine(ref))
	}
	return vpnDevice{}, usagef("use one of these ids instead of %q", plainLine(ref))
}

// vpnDevices are the caller's devices, in namespace when one is named.
func (a *App) vpnDevices(c *platform.Client, namespace, command string) ([]vpnDevice, json.RawMessage, error) {
	query := url.Values{}
	if namespace != "" {
		query.Set("namespace", namespace)
	}
	raw, err := c.Get("/vpn/devices", query)
	if err != nil {
		return nil, nil, vpnRefusal(c, command, err, false)
	}
	var page struct {
		Items []vpnDevice `json:"items"`
	}
	if err := platform.Decode(raw, &page); err != nil {
		return nil, nil, err
	}
	return page.Items, raw, nil
}

// vpnRefusal says a refusal for cw vpn: a token without one of its functions
// is told all four, the way a change's refusal is said otherwise.
func vpnRefusal(c *platform.Client, command string, err error, change bool) error {
	var refused *platform.APIError
	if errors.As(err, &refused) && refused.Code == "function_not_allowed" {
		return fmt.Errorf("%s: cw vpn takes %s; tick them in My Settings → API Tokens", refused.Message, vpnFunctions)
	}
	if change {
		return writeError(c, command, err)
	}
	return notOffered(c, command, err)
}

// vpnKey is a WireGuard key pair, each half in base64 as WireGuard writes it.
type vpnKey struct{ private, public string }

// newVPNKey makes a key pair as wg genkey does: 32 random bytes, clamped for X25519.
func newVPNKey() (vpnKey, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return vpnKey{}, err
	}
	raw[0] &= 248
	raw[31] = raw[31]&127 | 64
	return vpnKeyOf(base64.StdEncoding.EncodeToString(raw))
}

// vpnKeyOf is the pair of a private key in base64.
func vpnKeyOf(private string) (vpnKey, error) {
	private = strings.TrimSpace(private)
	raw, err := base64.StdEncoding.DecodeString(private)
	if err != nil || len(raw) != 32 {
		return vpnKey{}, errors.New("not a WireGuard private key")
	}
	key, err := ecdh.X25519().NewPrivateKey(raw)
	if err != nil {
		return vpnKey{}, err
	}
	return vpnKey{private: private, public: base64.StdEncoding.EncodeToString(key.PublicKey().Bytes())}, nil
}

// vpnDir is where cw keeps this computer's VPN keys and files for the
// platform at base: a folder of its own each, so that a key made on a copy of
// a platform, whose namespaces have the same codes, never stands in the way
// of one made on the platform itself.
func (a *App) vpnDir(base string) (string, error) {
	if a.configErr != nil {
		return "", fmt.Errorf("nowhere to keep the VPN key: %w", a.configErr)
	}
	folder := hostFileName(base)
	if strings.Trim(folder, ".") == "" {
		folder = "_"
	}
	return filepath.Join(a.configDir, "vpn", folder), nil
}

// tunnelFiles are a tunnel's key and file: <name>.key and <name>.conf.
type tunnelFiles struct{ name, key, conf string }

func filesOf(dir, name string) tunnelFiles {
	return tunnelFiles{name: name, key: filepath.Join(dir, name+".key"), conf: filepath.Join(dir, name+".conf")}
}

// localKey is a key kept here, and the tunnel it is kept for.
type localKey struct {
	files tunnelFiles
	key   vpnKey
}

// localKeys are the keys kept in dir by their public half; a file that is no
// key is passed over.
func localKeys(dir string) (map[string]localKey, error) {
	keys := map[string]localKey{}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return keys, nil
	}
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		name, isKey := strings.CutSuffix(entry.Name(), ".key")
		if !isKey || !entry.Type().IsRegular() || !tunnelName.MatchString(name) {
			continue
		}
		files := filesOf(dir, name)
		raw, err := os.ReadFile(files.key)
		if err != nil {
			continue
		}
		if key, err := vpnKeyOf(string(raw)); err == nil {
			keys[key.public] = localKey{files: files, key: key}
		}
	}
	return keys, nil
}

// keysHere are the keys kept here for the platform at base, none where cw keeps nothing.
func (a *App) keysHere(base string) map[string]localKey {
	dir, err := a.vpnDir(base)
	if err != nil {
		return nil
	}
	keys, _ := localKeys(dir)
	return keys
}

// forgetTunnel deletes a tunnel's key and file.
func forgetTunnel(files tunnelFiles) error {
	var failed []error
	for _, path := range []string{files.key, files.conf} {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			failed = append(failed, err)
		}
	}
	return errors.Join(failed...)
}

// fileTunnel is the tunnel a file's name is for: <name>.conf, a name wg-quick
// takes and nothing a path could read otherwise.
func fileTunnel(c *platform.Client, filename string) (string, error) {
	name, isConf := strings.CutSuffix(filename, ".conf")
	if !isConf || !tunnelName.MatchString(name) {
		return "", fmt.Errorf("%s names the file %q, which is no WireGuard tunnel's", c.Base, plainLine(filename))
	}
	return name, nil
}

// wgCommands are the settings wg-quick runs, as root: the platform's file never sets them.
var wgCommands = map[string]bool{"preup": true, "postup": true, "predown": true, "postdown": true}

// withPrivateKey is the platform's file with the line PrivateKey = private right
// after its first [Interface] line. A file that sets a key itself, or a command
// for wg-quick to run, is refused.
func withPrivateKey(text, private string) (string, error) {
	lines := strings.Split(strings.TrimRight(output.Clean(text), "\n"), "\n")
	out := make([]string, 0, len(lines)+1)
	placed := false
	for _, line := range lines {
		setting, _, _ := strings.Cut(line, "#")
		key, _, _ := strings.Cut(setting, "=")
		key = strings.TrimSpace(key)
		switch lower := strings.ToLower(key); {
		case lower == "privatekey":
			return "", errors.New("the platform's file sets a private key itself: cw did not write it")
		case wgCommands[lower]:
			return "", fmt.Errorf("the platform's file sets %s, a command wg-quick would run as root: cw did not write it", key)
		}
		out = append(out, line)
		if !placed && strings.EqualFold(key, "[Interface]") {
			out = append(out, "PrivateKey = "+private)
			placed = true
		}
	}
	if !placed {
		return "", errors.New("the platform's file has no [Interface]: cw did not write it")
	}
	return strings.Join(out, "\n") + "\n", nil
}

// vpnPeer is one [Peer] of a file: the server its comment names, its key and endpoint.
type vpnPeer struct{ name, key, endpoint string }

// peersOf reads a file's peers by the address each reaches (AllowedIPs, without /32).
func peersOf(text string) map[string]vpnPeer {
	peers := map[string]vpnPeer{}
	var current *vpnPeer
	address := ""
	keep := func() {
		if current != nil && address != "" {
			peers[address] = *current
		}
	}
	for _, line := range strings.Split(text, "\n") {
		setting, comment, _ := strings.Cut(line, "#")
		key, value, _ := strings.Cut(setting, "=")
		key, value = strings.ToLower(strings.TrimSpace(key)), strings.TrimSpace(value)
		if strings.HasPrefix(key, "[") {
			keep()
			current, address = nil, ""
			if key == "[peer]" {
				current = &vpnPeer{name: strings.TrimSpace(comment)}
			}
			continue
		}
		if current == nil {
			continue
		}
		switch key {
		case "publickey":
			current.key = value
		case "endpoint":
			current.endpoint = value
		case "allowedips":
			address = strings.TrimSuffix(value, "/32")
		}
	}
	keep()
	return peers
}

// peerChanges are the rows that say what a file changes against the one
// before: the servers it adds, takes away, or reaches anew (a key or endpoint).
func peerChanges(before, after map[string]vpnPeer, servers []vpnServer) [][]string {
	names := map[string]string{}
	for _, server := range servers {
		names[server.Address] = server.Name
	}
	nameOf := func(address string, peer vpnPeer) string {
		if name := names[address]; name != "" {
			return output.Text(name)
		}
		return output.Text(peer.name)
	}
	var rows [][]string
	for _, address := range sortedKeys(after) {
		peer := after[address]
		was, had := before[address]
		switch {
		case !had:
			rows = append(rows, []string{"  added", nameOf(address, peer), address})
		case was.key != peer.key || was.endpoint != peer.endpoint:
			rows = append(rows, []string{"  changed", nameOf(address, peer), address + " (its key or endpoint)"})
		}
	}
	for _, address := range sortedKeys(before) {
		if _, kept := after[address]; !kept {
			rows = append(rows, []string{"  taken away", nameOf(address, before[address]), address})
		}
	}
	return rows
}

func sortedKeys(peers map[string]vpnPeer) []string {
	keys := make([]string, 0, len(peers))
	for key := range peers {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

// shellSafe is a word a shell reads as it is.
var shellSafe = regexp.MustCompile(`^[A-Za-z0-9_./:@%+=,-]+$`)

// shellQuote is path as a command line to copy takes it: cw's folder on macOS
// is under "Application Support".
func shellQuote(path string) string {
	if shellSafe.MatchString(path) {
		return path
	}
	return "'" + strings.ReplaceAll(path, "'", `'\''`) + "'"
}
