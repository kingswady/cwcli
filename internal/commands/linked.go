package commands

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/kingswady/cwcli/internal/config"
	"github.com/kingswady/cwcli/internal/output"
	"github.com/kingswady/cwcli/internal/platform"
)

// A linked key is a person's own SSH key that the platform put on a server:
// the way in as root while the platform does not answer, and only then: no
// other time does cw read it. Every certificate's answer says which servers
// hold a key of the person's (linked_servers) and whether this one could
// (link). The platform's side, in deployment_workflow: docs/specs/linked-keys.md
// and cw-computers.md.

const (
	linkedFile      = "linked-servers.json"
	linkAnswersFile = "link-answers.json"
	// linkQuestionWait is how long ssh waits for an answer to the question.
	linkQuestionWait = 10 * time.Second
	// linkedFromOldToken is how long a server another API token named is kept
	// unsaid: no token that asks for certificates lives longer.
	linkedFromOldToken = 30 * 24 * time.Hour
)

// linkedServer is a server that holds a key of the person's, as the platform last said.
type linkedServer struct {
	ID         recordRef   `json:"id"`
	Name       string      `json:"name"`
	Host       string      `json:"host"`
	Port       json.Number `json:"port"`
	KnownHosts []string    `json:"known_hosts"`
	// ValidUntil is in 2100 for a link that never ends.
	ValidUntil string `json:"valid_until"`
	// Token marks the API token whose answer named it: an answer names the
	// servers of its token's namespaces only.
	Token string `json:"token,omitempty"`
	// Named is when an answer last named it.
	Named time.Time `json:"named"`
	// PublicKey is the key it holds, KeyName that key's name on the platform.
	PublicKey string `json:"public_key,omitempty"`
	KeyName   string `json:"key_name,omitempty"`
}

// label is the server's name on one line, or its id.
func (s linkedServer) label() string {
	return cmp.Or(plainLine(s.Name), s.ID.String())
}

// key is the linked key as cw names it.
func (s linkedServer) key() string {
	if name := plainLine(s.KeyName); name != "" {
		return `your key "` + name + `"`
	}
	return "a key of yours"
}

// linkedList is the servers that hold one key, on one platform.
type linkedList struct {
	Platform  string         `json:"platform"`
	PublicKey string         `json:"public_key"`
	Servers   []linkedServer `json:"servers"`
}

// linkedLists is what cw keeps in linkedFile: a list per platform and key.
type linkedLists []linkedList

func readLinked(dir string) (linkedLists, error) {
	raw, err := os.ReadFile(filepath.Join(dir, linkedFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var lists linkedLists
	if err := json.Unmarshal(raw, &lists); err != nil {
		return nil, fmt.Errorf("%s: %w", filepath.Join(dir, linkedFile), err)
	}
	return lists, nil
}

// on is the servers of the platform at base, once per key they hold.
func (lists linkedLists) on(base string) []linkedServer {
	var servers []linkedServer
	for _, list := range lists {
		if list.Platform != base {
			continue
		}
		for _, server := range list.Servers {
			server.PublicKey = list.PublicKey
			servers = append(servers, server)
		}
	}
	return servers
}

// perKey is servers of the platform at base as a list per key, in their order.
func perKey(base string, servers []linkedServer) linkedLists {
	var lists linkedLists
	for _, server := range servers {
		at := slices.IndexFunc(lists, func(list linkedList) bool { return sameKey(list.PublicKey, server.PublicKey) })
		if at < 0 {
			at = len(lists)
			lists = append(lists, linkedList{Platform: base, PublicKey: server.PublicKey})
		}
		server.PublicKey = "" // the list's
		lists[at].Servers = append(lists[at].Servers, server)
	}
	return lists
}

// keepLinked keeps the servers that hold a key of the person's, in place of
// those this token's answers named before, and says which are new. A server
// without its key holds the one the certificate was asked with. nil is a
// platform that does not say: what is kept stays.
func (a *App) keepLinked(c *platform.Client, login sshLogin, servers *[]linkedServer) {
	if servers == nil {
		return
	}
	lists, _ := readLinked(login.dir) // one that cannot be read is written anew
	before := lists.on(c.Base)
	token, at := tokenMark(c.Token), a.clock().UTC().Truncate(time.Second)
	var now, learned []linkedServer
	for _, server := range *servers {
		server.Token, server.Named = token, at
		server.PublicKey = cmp.Or(server.PublicKey, login.key.public)
		if !among(before, server) {
			learned = append(learned, server)
		}
		now = append(now, server)
	}
	for _, server := range before {
		lasts := at.Before(validUntil(server.ValidUntil)) && at.Before(server.Named.Add(linkedFromOldToken))
		if server.Token != token && !among(now, server) && lasts {
			now = append(now, server)
		}
	}
	lists = slices.DeleteFunc(lists, func(list linkedList) bool { return list.Platform == c.Base })
	lists = append(lists, perKey(c.Base, now)...)
	if err := config.WritePrivateJSON(filepath.Join(login.dir, linkedFile), lists); err != nil {
		fmt.Fprintf(a.stderr, "cw: could not keep the list of linked servers: %v\n", err)
		return
	}
	a.sayLinked(hostOf(c.Base), learned)
	a.sayVariables(learned, now)
}

// among says whether servers have server with the key it holds.
func among(servers []linkedServer, server linkedServer) bool {
	return slices.ContainsFunc(servers, func(other linkedServer) bool {
		return other.ID == server.ID && sameKey(other.PublicKey, server.PublicKey)
	})
}

// sayLinked says which servers hold a key since the last answer.
func (a *App) sayLinked(host string, learned []linkedServer) {
	for _, list := range perKey("", learned) {
		names := make([]string, len(list.Servers))
		for i, server := range list.Servers {
			names[i] = server.label()
		}
		fmt.Fprintf(a.stderr, "cw: %s is linked to %s: with -u root it signs you in there when %s does not answer\n",
			list.Servers[0].key(), strings.Join(names, ", "), host)
	}
}

// sayVariables prints, for the learned servers no variable names a key for,
// the line that does: one line for the key that most of all the servers hold,
// and one for each server that only holds another.
func (a *App) sayVariables(learned, all []linkedServer) {
	var said []string
	for _, server := range learned {
		id := server.ID.String()
		if path, _ := a.keyPath("", id); path != "" || !isID(id) {
			continue
		}
		name, key := keyVariable+"_"+id, server.key()
		most := slices.MaxFunc(perKey("", all), func(a, b linkedList) int { return len(a.Servers) - len(b.Servers) })
		if slices.ContainsFunc(most.Servers, func(other linkedServer) bool { return other.ID == server.ID }) {
			name, key = keyVariable, most.Servers[0].key()
		}
		if !slices.Contains(said, name) {
			said = append(said, name)
			fmt.Fprintf(a.stderr, "cw: for that, cw needs the path of %s %s\n", key, setVariable(runtime.GOOS, name))
		}
	}
}

// setVariable says where the variable name is set for good on goos, and the
// line for it. cw does not know the key's path.
func setVariable(goos, name string) string {
	if goos == "windows" {
		return "in " + name + ", set once in a terminal: setx " + name + " <its path>"
	}
	return "in " + name + ", set in your shell's profile: export " + name + "=<its path>"
}

// tokenMark tells one API token from another and says nothing of it.
func tokenMark(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:6])
}

// find is the servers of the platform at base that hold any key and are meant
// by ref: the one with that id, else all with that name in any case.
func (lists linkedLists) find(base, ref string) []linkedServer {
	var found []linkedServer
	for _, server := range lists.on(base) {
		id := server.ID.String()
		named := id == ref || !isID(ref) && strings.EqualFold(output.Clean(server.Name), ref)
		known := slices.ContainsFunc(found, func(other linkedServer) bool { return other.ID == server.ID })
		// The id names files: nothing but an id will do.
		if named && !known && isID(id) {
			found = append(found, server)
		}
	}
	return found
}

// serverID is resolveID for cw servers ssh: when the platform does not answer
// the lookup, the server is found among the linked ones, and silence is why.
func (a *App) serverID(c *platform.Client, dir, ref, namespace string) (id string, silence, err error) {
	id, err = a.resolveID(c, resourceNamed("servers"), ref, scope{namespace: namespace}, output.Table{})
	if _, silent := platform.NoAnswer(err); !silent {
		return id, nil, err
	}
	lists, readErr := readLinked(dir)
	if readErr != nil {
		return "", nil, noWayIn(err, "the list of linked servers cannot be read: %v", readErr)
	}
	found := lists.find(c.Base, ref)
	ids := make([]string, len(found))
	for i, server := range found {
		ids[i] = server.ID.String()
	}
	switch {
	case len(found) == 0:
		return "", nil, noWayIn(err, "%s is linked to no key of yours, as far as cw knows%s", ref, lists.others(c.Base))
	case len(found) > 1:
		return "", nil, noWayIn(err, "%d linked servers are named %q: use the id, %s", len(found), ref, strings.Join(ids, " or "))
	case namespace != "":
		// The list has no namespaces: this could be another one's server of that name.
		return "", nil, noWayIn(err, "cw cannot tell the namespace of the linked server %s now: use its id, %s", ref, ids[0])
	}
	return ids[0], err, nil
}

// others names the servers of the platform at base that hold a key, with their
// ids: what else could have been meant.
func (lists linkedLists) others(base string) string {
	var names []string
	for _, server := range lists.on(base) {
		if name := server.label() + " (" + plainLine(server.ID.String()) + ")"; !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return ""
	}
	return "; linked are " + strings.Join(names, ", ")
}

// noWayIn is why cw does not sign in without the platform, on a line after
// what the platform's silence looked like.
func noWayIn(silence error, format string, args ...any) error {
	return fmt.Errorf("%w\n%s", silence, fmt.Sprintf(format, args...))
}

// signInUnanswered signs in while the platform does not answer: with a
// certificate it signed for cw's own key before, while that is valid, else as
// root with the person's linked key, which keyFlag or a variable names.
func (a *App) signInUnanswered(c *platform.Client, server sshServer, login sshLogin, keyFlag string, silence error) error {
	lists, readErr := readLinked(login.dir)
	name := server.typed
	if found := lists.find(c.Base, server.id); len(found) > 0 {
		name = found[0].label()
	}
	why, _ := platform.NoAnswer(silence)
	say := func(with string) {
		if server.reason != "" {
			with += "; --reason reaches nobody"
		}
		fmt.Fprintf(a.stderr, "cw: %s does not answer (%s); signing in to %s with %s\n", hostOf(c.Base), plainLine(why), name, with)
	}
	certified := func(kept sshCertificate) error {
		say("the certificate it signed before, valid until " + output.Clean(kept.ValidBefore) + " UTC")
		return a.signInCertified(server, login, kept)
	}
	var kept sshCertificate
	valid := false
	if own, err := a.readOwnKey(ownKeyPath(login.dir, c.Base)); err == nil {
		login.key = own
		kept, valid = a.keptCertificate(login.dir, server.kept(), own.public)
	}
	// Without a host key to check, a certificate is no way in here either.
	valid = valid && len(hostKeys(kept.KnownHosts)) > 0
	if valid && !kept.Failed {
		return certified(kept)
	}
	linked, key, err := a.usableLink(c.Base, server, keyFlag, lists, readErr, name)
	if err != nil {
		if valid {
			fmt.Fprintf(a.stderr, "cw: %v\n", err)
			return certified(kept) // ssh failed with it once: it may have been the connection
		}
		return noWayIn(silence, "%v", err)
	}
	login.key = key
	args, err := linkedArgs(login, linked)
	if err != nil {
		return err
	}
	say("your linked key")
	return a.runSSH(args)
}

// usableLink is the linked server and the person's key that signs in to it now,
// or why there is none. The key is read last, where it could open the server.
func (a *App) usableLink(base string, server sshServer, keyFlag string, lists linkedLists, readErr error, name string) (linkedServer, sshKey, error) {
	refused := func(err error) (linkedServer, sshKey, error) { return linkedServer{}, sshKey{}, err }
	if readErr != nil {
		return refused(fmt.Errorf("the list of linked servers cannot be read: %w", readErr))
	}
	held := slices.DeleteFunc(lists.on(base), func(other linkedServer) bool { return other.ID.String() != server.id })
	if len(held) == 0 {
		return refused(fmt.Errorf("%s is linked to no key of yours, as far as cw knows%s", name, lists.others(base)))
	}
	path, from := a.keyPath(keyFlag, server.id)
	if path == "" || server.account != rootAccount {
		return refused(a.whyNoKeyIsRead(held, server.account, path != ""))
	}
	key, err := a.namedKey(path, from)
	if err != nil {
		return refused(err)
	}
	for _, linked := range held {
		if sameKey(linked.PublicKey, key.public) {
			return linked, key, a.linkedRefusal(linked)
		}
	}
	return refused(fmt.Errorf("%s is linked to %s, not to %s: name that one with --key", name, keysOf(held), key.path))
}

// whyNoKeyIsRead says what is missing to sign in to a server with a key it
// holds: a key that would do, one named, or -u root.
func (a *App) whyNoKeyIsRead(held []linkedServer, account string, named bool) error {
	usable := slices.DeleteFunc(slices.Clone(held), func(linked linkedServer) bool { return a.linkedRefusal(linked) != nil })
	if len(usable) == 0 {
		return a.linkedRefusal(held[0])
	}
	name := usable[0].label()
	if named {
		return fmt.Errorf("your key is linked to %s for root only: add -u root", name)
	}
	asRoot := ""
	if account != rootAccount {
		asRoot = ", and add -u root: a linked key opens root only"
	}
	return fmt.Errorf("%s is linked to %s: pass --key with its path, or set %s to it%s", name, keysOf(usable), keyVariable, asRoot)
}

// keysOf names the keys servers hold.
func keysOf(servers []linkedServer) string {
	keys := make([]string, len(servers))
	for i, server := range servers {
		keys[i] = server.key()
	}
	return strings.Join(keys, " or ")
}

// linkedRefusal is why the key linked to server does not sign in to it now, or nil.
func (a *App) linkedRefusal(server linkedServer) error {
	name := server.label()
	switch {
	case !a.clock().Before(validUntil(server.ValidUntil)):
		return fmt.Errorf("your key's link to %s ended %s UTC", name, plainLine(server.ValidUntil))
	case len(hostKeys(server.KnownHosts)) == 0:
		return fmt.Errorf("cw has no host key to check %s by, and signs in to no server unchecked", name)
	}
	if err := checkTarget(rootAccount, server.Host, server.Port); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

// linkedArgs is ssh's command line for the key alone, as root, the host key
// checked against the platform's pin, which it writes for ssh to read.
func linkedArgs(login sshLogin, server linkedServer) ([]string, error) {
	pinned := keptPath(login.dir, server.ID.String()+"-linked", "-known_hosts")
	if err := os.WriteFile(pinned, []byte(strings.Join(hostKeys(server.KnownHosts), "\n")+"\n"), 0o600); err != nil {
		return nil, err
	}
	args := []string{
		"-i", login.key.path,
		"-o", "IdentitiesOnly=yes",
		"-o", "UserKnownHostsFile=" + optionPath(pinned),
		"-o", "StrictHostKeyChecking=yes",
	}
	return append(args, sshTarget(rootAccount, server.Host, server.Port, login.command)...), nil
}

// hostKeys is the known_hosts lines that hold something.
func hostKeys(lines []string) []string {
	return slices.DeleteFunc(slices.Clone(lines), func(line string) bool { return strings.TrimSpace(line) == "" })
}

// linkOffer is a certificate answer's link: whether the person could link a key
// to this server, or renew its link (Ends, UTC), and the page where that is done.
type linkOffer struct {
	Offer bool   `json:"offer"`
	Ends  string `json:"ends"`
	URL   string `json:"url"`
}

// linkAnswer is one server cw asked about; Ends as the offer had it.
type linkAnswer struct {
	Platform string    `json:"platform"`
	Server   recordRef `json:"server"`
	Ends     string    `json:"ends"`
}

func (l linkAnswer) sameServer(other linkAnswer) bool {
	return l.Platform == other.Platform && l.Server == other.Server
}

// offerLink asks once per server whether to link a key to it, and again
// when the link is about to end. It never holds the sign-in up for longer than
// the question waits, and never fails it. True when the person went to link it.
func (a *App) offerLink(c *platform.Client, server sshServer, login sshLogin, link *linkOffer) (linking bool) {
	if link == nil || !link.Offer || len(login.command) > 0 || !a.someoneIsThere() {
		return false
	}
	about := linkAnswer{Platform: c.Base, Server: recordRef(server.id), Ends: link.Ends}
	path := filepath.Join(login.dir, linkAnswersFile)
	var answers []linkAnswer
	if raw, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(raw, &answers) // one that cannot be read is written anew
	}
	at := slices.IndexFunc(answers, about.sameServer)
	if at >= 0 && (link.Ends == "" || answers[at].Ends == link.Ends) {
		return false
	}
	asked, linking := a.askToLink(c, server, link)
	if !asked {
		return false
	}
	if at >= 0 {
		answers[at] = about
	} else {
		answers = append(answers, about)
	}
	if err := config.WritePrivateJSON(path, answers); err != nil {
		fmt.Fprintf(a.stderr, "cw: could not keep the answer: %v\n", err)
	}
	return linking
}

// askToLink asks, and on yes opens the page; asked is false when it could not ask now.
func (a *App) askToLink(c *platform.Client, server sshServer, link *linkOffer) (asked, linking bool) {
	host := hostOf(c.Base)
	about := fmt.Sprintf("cw: no key of yours is linked to %s; a linked one signs you in as root when %s does not answer\n", server.typed, host)
	if link.Ends != "" {
		about = fmt.Sprintf("cw: your key's link to %s ends %s UTC; it signs you in as root when %s does not answer\n",
			server.typed, plainLine(link.Ends), host)
	}
	address, err := onPlatform(c.Base, link.URL)
	if err != nil {
		fmt.Fprintf(a.stderr, "%scw: %v to link it on; My Settings → SSH Keys links it\n", about, err)
		return true, false
	}
	if a.askLine == nil {
		fmt.Fprintf(a.stderr, "%scw: link it: %s\n", about, address)
		return true, false
	}
	seconds := strconv.Itoa(int(linkQuestionWait.Seconds()))
	answer, asked := a.askLine(about+"Link it now? [y/N] ("+seconds+" s) ", linkQuestionWait)
	if !asked {
		return false, false
	}
	switch strings.ToLower(strings.TrimSpace(answer)) {
	case "y", "yes":
		a.openLink(address)
		return true, true
	case "n", "no", "":
		fmt.Fprintln(a.stderr, "cw: not now; My Settings → SSH Keys links it any time")
		return true, false
	}
	// Begun before the question came. Not repeated here: it may be a passphrase.
	fmt.Fprintln(a.stderr, "cw: that line was read here, not by ssh: type it again")
	return false, false
}

// openLink opens the platform's own page in the browser, and prints it: cw
// goes on whether a browser opens or not.
func (a *App) openLink(address string) {
	fmt.Fprintf(a.stderr, "cw: opening %s\n", address)
	if err := a.openBrowser(address); err != nil {
		fmt.Fprintf(a.stderr, "cw: no browser opened (%v): open the address yourself\n", err)
	}
}

// onPlatform is the page the platform names, on the host cw is logged in to:
// never another one, and right where the platform goes by two names
// (www.cloudwady.com, whose own links say cloudwady.com).
func onPlatform(base, address string) (string, error) {
	page, err := url.Parse(address)
	if err != nil || !strings.HasPrefix(page.Path, "/") {
		return "", errors.New("the platform named no page")
	}
	return base + page.RequestURI(), nil
}

// hostOf is a platform's name as cw says it: cloudwady.com.
func hostOf(base string) string {
	parsed, err := url.Parse(base)
	if err != nil {
		return base
	}
	return parsed.Host
}

// plainLine is a text of the platform on one line, clean for the terminal.
func plainLine(text string) string {
	return strings.Join(strings.Fields(output.Clean(text)), " ")
}
