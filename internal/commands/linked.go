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
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/kingswady/cwcli/internal/config"
	"github.com/kingswady/cwcli/internal/output"
	"github.com/kingswady/cwcli/internal/platform"
)

// A linked key is a person's own SSH key that the platform put on a server:
// the way in while the platform does not answer, and only then. Every certificate's answer says which servers hold the key it was
// asked with (linked_servers) and whether this one could (link). The
// platform's side, in deployment_workflow: docs/specs/linked-keys.md.

const (
	linkedFile      = "linked-servers.json"
	linkAnswersFile = "link-answers.json"
	// linkQuestionWait is how long ssh waits for an answer to the question.
	linkQuestionWait = 10 * time.Second
	// linkedFromOldToken is how long a server another API token named is kept
	// unsaid: no token that asks for certificates lives longer.
	linkedFromOldToken = 30 * 24 * time.Hour
)

// linkedServer is a server that holds a key, as the platform last said.
type linkedServer struct {
	ID         recordRef   `json:"id"`
	Name       string      `json:"name"`
	Host       string      `json:"host"`
	Port       json.Number `json:"port"`
	KnownHosts []string    `json:"known_hosts"`
	// Opens is odoo or root; root opens the odoo shell too.
	Opens string `json:"opens"`
	// ValidUntil is in 2100 for a link that never ends.
	ValidUntil string `json:"valid_until"`
	// Token marks the API token whose answer named it: an answer names the
	// servers of its token's namespaces only.
	Token string `json:"token,omitempty"`
	// Named is when an answer last named it.
	Named time.Time `json:"named"`
}

// label is the server's name on one line, or its id.
func (s linkedServer) label() string {
	return cmp.Or(plainLine(s.Name), s.ID.String())
}

// linkedList is the servers that hold one key, on one platform.
type linkedList struct {
	Platform  string         `json:"platform"`
	PublicKey string         `json:"public_key"`
	Servers   []linkedServer `json:"servers"`
}

// linkedLists is what cw keeps in linkedFile: a list per platform and key, as
// a server can have a key of its own (CW_SERVER_SSH_<server id>).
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

// keepLinked keeps the servers that hold login's key, in place of those this
// token's answers named before, and says which are new. nil is a platform that
// does not say: what is kept stays.
func (a *App) keepLinked(c *platform.Client, login sshLogin, servers *[]linkedServer) {
	if servers == nil {
		return
	}
	lists, _ := readLinked(login.dir) // one that cannot be read is written anew
	var before []linkedServer
	lists = slices.DeleteFunc(lists, func(list linkedList) bool {
		ours := list.Platform == c.Base && sameKey(list.PublicKey, login.public)
		if ours {
			before = append(before, list.Servers...)
		}
		return ours
	})
	token, at := tokenMark(c.Token), a.clock().UTC().Truncate(time.Second)
	var now []linkedServer
	var learned []string
	for _, server := range *servers {
		server.Token, server.Named = token, at
		if !among(before, server.ID) {
			learned = append(learned, server.label())
		}
		now = append(now, server)
	}
	for _, server := range before {
		lasts := at.Before(validUntil(server.ValidUntil)) && at.Before(server.Named.Add(linkedFromOldToken))
		if server.Token != token && !among(now, server.ID) && lasts {
			now = append(now, server)
		}
	}
	if len(now) > 0 {
		lists = append(lists, linkedList{Platform: c.Base, PublicKey: login.public, Servers: now})
	}
	if err := config.WritePrivateJSON(filepath.Join(login.dir, linkedFile), lists); err != nil {
		fmt.Fprintf(a.stderr, "cw: could not keep the list of linked servers: %v\n", err)
		return
	}
	if len(learned) > 0 {
		fmt.Fprintf(a.stderr, "cw: your key is linked to %s: it signs you in there when %s does not answer\n",
			strings.Join(learned, ", "), hostOf(c.Base))
	}
}

func among(servers []linkedServer, id recordRef) bool {
	return slices.ContainsFunc(servers, func(server linkedServer) bool { return server.ID == id })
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
	for _, list := range lists {
		if list.Platform != base {
			continue
		}
		for _, server := range list.Servers {
			id := server.ID.String()
			named := id == ref || !isID(ref) && strings.EqualFold(output.Clean(server.Name), ref)
			// The id names files: nothing but an id will do.
			if named && !among(found, server.ID) && isID(id) {
				found = append(found, server)
			}
		}
	}
	return found
}

// holding is the server with that id, as the list for public says it.
func (lists linkedLists) holding(base, id, public string) (linkedServer, bool) {
	for _, list := range lists {
		if list.Platform != base || !sameKey(list.PublicKey, public) {
			continue
		}
		for _, server := range list.Servers {
			if server.ID.String() == id {
				return server, true
			}
		}
	}
	return linkedServer{}, false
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
		return "", nil, noWayIn(err, "%s is not linked to your key, as far as cw knows%s", ref, lists.others(c.Base))
	case len(found) > 1:
		return "", nil, noWayIn(err, "%d linked servers are named %q: use the id, %s", len(found), ref, strings.Join(ids, " or "))
	case namespace != "":
		// The list has no namespaces: this could be another one's server of that name.
		return "", nil, noWayIn(err, "cw cannot tell the namespace of the linked server %s now: use its id, %s", ref, ids[0])
	}
	return ids[0], err, nil
}

// others names the servers of the platform at base that are linked to a key,
// with their ids: what else could have been meant.
func (lists linkedLists) others(base string) string {
	var names []string
	for _, list := range lists {
		for _, server := range list.Servers {
			name := server.label() + " (" + plainLine(server.ID.String()) + ")"
			if list.Platform == base && !slices.Contains(names, name) {
				names = append(names, name)
			}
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
// certificate kept from before while it is valid, else with the linked key.
func (a *App) signInUnanswered(c *platform.Client, server sshServer, login sshLogin, silence error) error {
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
	kept, valid := a.keptCertificate(login.dir, server.kept(), login.public)
	// Without a host key to check, a certificate is no way in here either.
	valid = valid && len(hostKeys(kept.KnownHosts)) > 0
	if valid && !kept.Failed {
		return certified(kept)
	}
	linked, err := a.usableLink(c.Base, server, login, lists, readErr, name)
	if err != nil {
		if valid {
			return certified(kept) // ssh failed with it once: it may have been the connection
		}
		return noWayIn(silence, "%v", err)
	}
	args, err := linkedArgs(login, server.account, linked)
	if err != nil {
		return err
	}
	say("your linked key")
	return a.runSSH(args)
}

// usableLink is the linked server the key signs in to now, or why there is none.
func (a *App) usableLink(base string, server sshServer, login sshLogin, lists linkedLists, readErr error, name string) (linkedServer, error) {
	if readErr != nil {
		return linkedServer{}, fmt.Errorf("the list of linked servers cannot be read: %w", readErr)
	}
	linked, held := lists.holding(base, server.id, login.public)
	switch {
	case held:
		return linked, a.linkedRefusal(linked, server.account)
	case len(lists.find(base, server.id)) > 0:
		return linkedServer{}, fmt.Errorf("%s is linked to another key of yours, not to %s: name that one with --key", name, login.key)
	}
	return linkedServer{}, fmt.Errorf("%s is not linked to your key, as far as cw knows%s", name, lists.others(base))
}

// linkedRefusal is why the key linked to server does not sign in to account now, or nil.
func (a *App) linkedRefusal(server linkedServer, account string) error {
	name := server.label()
	switch {
	case !a.clock().Before(validUntil(server.ValidUntil)):
		return fmt.Errorf("your key's link to %s ended %s UTC", name, plainLine(server.ValidUntil))
	case account == rootAccount && server.Opens != rootAccount:
		return fmt.Errorf("your key is linked to %s for the odoo shell only, not for root", name)
	case len(hostKeys(server.KnownHosts)) == 0:
		return fmt.Errorf("cw has no host key to check %s by, and signs in to no server unchecked", name)
	}
	if err := checkTarget(linkedLogins[account], server.Host, server.Port); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

// linkedLogins are the logins a linked key signs in to, by account: root's own,
// or the one whose key line forces the odoo shell.
var linkedLogins = map[string]string{odooAccount: "appshell", rootAccount: "root"}

// linkedArgs is ssh's command line for the key alone, the host key checked
// against the platform's pin, which it writes for ssh to read.
func linkedArgs(login sshLogin, account string, server linkedServer) ([]string, error) {
	pinned := keptPath(login.dir, server.ID.String()+"-linked", "-known_hosts")
	if err := os.WriteFile(pinned, []byte(strings.Join(hostKeys(server.KnownHosts), "\n")+"\n"), 0o600); err != nil {
		return nil, err
	}
	args := []string{
		"-i", login.key,
		"-o", "IdentitiesOnly=yes",
		"-o", "UserKnownHostsFile=" + optionPath(pinned),
		"-o", "StrictHostKeyChecking=yes",
	}
	return append(args, sshTarget(linkedLogins[account], server.Host, server.Port, login.command)...), nil
}

// hostKeys is the known_hosts lines that hold something.
func hostKeys(lines []string) []string {
	return slices.DeleteFunc(slices.Clone(lines), func(line string) bool { return strings.TrimSpace(line) == "" })
}

// linkOffer is a certificate answer's link: whether the key could be linked to
// this server, or its link renewed (Ends, UTC), and the page where that is done.
type linkOffer struct {
	Offer bool   `json:"offer"`
	Ends  string `json:"ends"`
	URL   string `json:"url"`
}

// linkAnswer is one server and key cw asked about; Ends as the offer had it.
type linkAnswer struct {
	Platform  string    `json:"platform"`
	Server    recordRef `json:"server"`
	PublicKey string    `json:"public_key"`
	Ends      string    `json:"ends"`
}

func (l linkAnswer) sameLink(other linkAnswer) bool {
	return l.Platform == other.Platform && l.Server == other.Server && sameKey(l.PublicKey, other.PublicKey)
}

// offerLink asks once, per server and key, whether to link the key, and again
// when its link is about to end. It never holds the sign-in up for longer than
// the question waits, and never fails it. True when the person went to link it.
func (a *App) offerLink(c *platform.Client, server sshServer, login sshLogin, link *linkOffer) (linking bool) {
	if link == nil || !link.Offer || len(login.command) > 0 || !a.stdinIsTerminal() || !a.stderrIsTerminal() {
		return false
	}
	about := linkAnswer{Platform: c.Base, Server: recordRef(server.id), PublicKey: login.public, Ends: link.Ends}
	path := filepath.Join(login.dir, linkAnswersFile)
	var answers []linkAnswer
	if raw, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(raw, &answers) // one that cannot be read is written anew
	}
	at := slices.IndexFunc(answers, about.sameLink)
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
	about := fmt.Sprintf("cw: your key is not linked to %s; linked, it signs you in when %s does not answer\n", server.typed, host)
	if link.Ends != "" {
		about = fmt.Sprintf("cw: your key's link to %s ends %s UTC; it signs you in when %s does not answer\n",
			server.typed, plainLine(link.Ends), host)
	}
	address, err := onPlatform(c.Base, link.URL)
	if err != nil {
		fmt.Fprintf(a.stderr, "%scw: %v; My Settings → SSH Keys links it\n", about, err)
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

// openLink opens the platform's own page in the browser, and prints it: the
// sign-in goes on whether a browser opens or not.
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
		return "", errors.New("the platform named no page to link it on")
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
