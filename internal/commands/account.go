package commands

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/kingswady/cwcli/internal/config"
	"github.com/kingswady/cwcli/internal/output"
	"github.com/kingswady/cwcli/internal/platform"
)

const tokenPrefix = "cwk_"

type whoamiData struct {
	Login      string `json:"login"`
	Name       string `json:"name"`
	Namespaces []struct {
		Name  string `json:"name"`
		Code  string `json:"code"`
		Level string `json:"level"`
		// VPNFile names the namespace's VPN file (vpn.go); "" from a platform before it.
		VPNFile string `json:"vpn_file"`
	} `json:"namespaces"`
	// Computers are the caller's computers cw may sign in from (computer.go);
	// nil from a platform before them.
	Computers *struct {
		Approved   []string `json:"approved"`
		ApproveURL string   `json:"approve_url"`
	} `json:"computers"`
}

func (a *App) login(args []string) error {
	fs := a.newFlags("login")
	urlFlag := fs.String("url", "", "platform URL (default "+config.DefaultURL+")")
	withToken := fs.Bool("with-token", false, "read the token from standard input")
	if _, err := parseArgs(fs, args); err != nil {
		return err
	}
	if a.configErr != nil {
		return a.configErr // before asking for a token there is nowhere to keep
	}
	base, source, err := a.platform(*urlFlag)
	if err != nil {
		return err
	}
	token, err := a.readToken(base+platformNote(source), *withToken)
	if err != nil {
		return err
	}
	if !strings.HasPrefix(token, tokenPrefix) {
		return usagef("that is not an API token — they start with %s (create one in My Settings → API Tokens)", tokenPrefix)
	}
	me, err := checkToken(&platform.Client{Base: base, Token: token, HTTP: a.httpClient, UserAgent: a.userAgent()})
	if err != nil {
		return err
	}
	where, err := a.secrets.Set(base, token)
	if err != nil {
		return fmt.Errorf("saving the token: %w", err)
	}
	cfg := a.loadConfig()
	cfg.URL = base
	cfg.Remember(base)
	if err := a.saveConfig(cfg); err != nil {
		return fmt.Errorf("saving the config: %w", err)
	}
	if me == nil {
		fmt.Fprintf(a.stdout, "Logged in to %s (this token may not read your identity).\n", base)
	} else {
		fmt.Fprintf(a.stdout, "Logged in to %s as %s (%s).\n", base, output.Clean(me.Name), output.Clean(me.Login))
	}
	fmt.Fprintf(a.stdout, "Token saved in %s.\n", where)
	return nil
}

// checkToken asks /whoami; a token without that function is still a valid token.
func checkToken(c *platform.Client) (*whoamiData, error) {
	me, err := identity(context.Background(), c)
	if functionNotAllowed(err) {
		return nil, nil
	}
	return me, err
}

// functionNotAllowed: the token does not hold the function it called.
func functionNotAllowed(err error) bool {
	var refused *platform.APIError
	return errors.As(err, &refused) && refused.Code == "function_not_allowed"
}

// identity is who the token acts as, from /whoami.
func identity(ctx context.Context, c *platform.Client) (*whoamiData, error) {
	raw, err := c.GetContext(ctx, "/whoami", nil)
	if err != nil {
		return nil, err
	}
	var me whoamiData
	if err := platform.Decode(raw, &me); err != nil {
		return nil, err
	}
	return &me, nil
}

// readToken asks for the token; target is the platform as the prompt names it.
func (a *App) readToken(target string, fromStdin bool) (string, error) {
	if fromStdin || a.readSecret == nil {
		raw, err := io.ReadAll(io.LimitReader(a.stdin, 4096))
		return strings.TrimSpace(string(raw)), err
	}
	// Say where the token will go before asking for it (--url picks another platform).
	fmt.Fprintf(a.stderr, "Logging in to %s\n", target)
	token, err := a.readSecret("Paste your API token (My Settings → API Tokens): ")
	return strings.TrimSpace(token), err
}

func (a *App) logout(args []string) error {
	fs := a.newFlags("logout")
	fs.Usage = func() {
		fmt.Fprint(a.stderr, "Usage: cw logout\n\n"+
			"Forgets the saved token and deletes cw's own key for the platform: the next sign-in to a server\n"+
			"from this computer is approved anew. Remove the computer in My Settings → SSH Keys too.\n")
	}
	if _, err := parseArgs(fs, args); err != nil {
		return err
	}
	base, err := a.baseURL("")
	if err != nil {
		return err
	}
	if err := a.secrets.Delete(base); err != nil {
		return err
	}
	cfg := a.loadConfig()
	cfg.Forget(base)
	saveErr := a.saveConfig(cfg)
	if saveErr != nil {
		saveErr = fmt.Errorf("the token is forgotten, but saving the config failed: %w", saveErr)
	} else {
		fmt.Fprintf(a.stdout, "Logged out of %s. Revoke the token in My Settings → API Tokens if it may have leaked.\n", base)
	}
	// Last: once the key is gone nothing else may keep cw from saying so.
	hadKey, keyErr := a.forgetOwnKey(base)
	if hadKey {
		fmt.Fprintln(a.stdout, "cw's key on this computer is deleted: remove the computer in My Settings → SSH Keys too.")
	}
	return errors.Join(saveErr, keyErr)
}

func (a *App) whoami(args []string) error {
	fs := a.newFlags("whoami")
	asJSON := fs.Bool("json", false, "print the API response as JSON")
	colorMode := fs.String("color", "auto", "auto (in a terminal, unless NO_COLOR is set), always or never")
	if _, err := parseArgs(fs, args); err != nil {
		return err
	}
	color, err := a.useColor(*colorMode, *asJSON)
	if err != nil {
		return err
	}
	c, err := a.client()
	if err != nil {
		return err
	}
	raw, err := c.Get("/whoami", nil)
	if err != nil {
		return err
	}
	if *asJSON {
		return output.WriteJSON(a.stdout, raw)
	}
	var me whoamiData
	if err := platform.Decode(raw, &me); err != nil {
		return err
	}
	fmt.Fprintf(a.stdout, "%s (%s) on %s\n", output.Clean(me.Name), output.Clean(me.Login), c.Base)
	if expires, ok := output.ParseTime(c.TokenExpires); ok {
		fmt.Fprintf(a.stdout, "Token expires %s (%s)\n", expires.Local().Format("2006-01-02 15:04"), output.Until(a.clock(), expires))
	}
	fmt.Fprintln(a.stdout)
	return a.printNamespaces(me, color)
}

func (a *App) printNamespaces(me whoamiData, color bool) error {
	rows := make([][]string, 0, len(me.Namespaces))
	for _, ns := range me.Namespaces {
		rows = append(rows, []string{output.Clean(ns.Name), output.Clean(ns.Code), output.Clean(ns.Level)})
	}
	return output.WriteTable(a.stdout, output.Table{Color: color}.Headers([]string{"NAMESPACE", "CODE", "LEVEL"}), rows)
}

// namespaces lists the token's namespaces and the caller's level in each:
// the codes --namespace takes.
func (a *App) namespaces(args []string) error {
	fs := a.newFlags("namespaces")
	asJSON := fs.Bool("json", false, "print the namespaces as JSON")
	colorMode := fs.String("color", "auto", "auto (in a terminal, unless NO_COLOR is set), always or never")
	if positional, err := parseArgs(fs, args); err != nil {
		return err
	} else if len(positional) > 0 {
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
	raw, err := c.Get("/whoami", nil)
	if err != nil {
		return err
	}
	if *asJSON {
		var only struct {
			Namespaces json.RawMessage `json:"namespaces"`
		}
		if err := json.Unmarshal(raw, &only); err != nil {
			return err
		}
		return output.WriteJSON(a.stdout, only.Namespaces)
	}
	var me whoamiData
	if err := platform.Decode(raw, &me); err != nil {
		return err
	}
	if len(me.Namespaces) == 0 {
		fmt.Fprintln(a.stderr, "This token reaches no namespace.")
		return nil
	}
	return a.printNamespaces(me, color)
}

// use switches the saved platform to one logged in to before.
func (a *App) use(args []string) error {
	fs := a.newFlags("use")
	positional, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	cfg := a.loadConfig()
	if len(positional) == 0 {
		current, _ := a.baseURL("")
		if len(cfg.Platforms) == 0 {
			fmt.Fprintf(a.stdout, "Using %s. Log in to another with: cw login --url <address>\n", current)
			return nil
		}
		for _, known := range cfg.Platforms {
			marker := "  "
			if known == current {
				marker = "* "
			}
			fmt.Fprintln(a.stdout, marker+known)
		}
		return nil
	}
	if len(positional) != 1 {
		return usagef("usage: cw use [<platform address>]")
	}
	base, err := normalizeURL(positional[0])
	if err != nil {
		return err
	}
	if _, err := a.secrets.Get(base); err != nil {
		return fmt.Errorf("not logged in to %s — run: cw login --url %s", base, base)
	}
	cfg.URL = base
	cfg.Remember(base)
	if err := a.saveConfig(cfg); err != nil {
		return err
	}
	fmt.Fprintf(a.stdout, "Now using %s.\n", base)
	return nil
}

// platformNote explains a URL the user did not type on this command line.
func platformNote(source string) string {
	switch source {
	case config.FromEnv:
		return " (from CW_URL)"
	case config.FromSaved:
		return " (your last platform — use --url for another)"
	}
	return ""
}
