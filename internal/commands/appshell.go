package commands

import (
	"fmt"

	"github.com/kingswady/cwcli/internal/output"
)

// cw apps ssh opens an app's shell from this machine, what the dashboard's app
// shell opens: bash in its container, or Odoo's shell with --shell. Like cw
// servers ssh it signs in with a certificate the platform signs for cw's own
// key, to the login appshell on the app's server; the certificate forces that
// shell, so it runs no command of its own, and without the platform there is
// no way in. The platform's side, in deployment_workflow:
// docs/specs/ssh-odoo-default-root-owners.md.

// appShellAccount is the account an app shell's certificate opens.
const appShellAccount = "app"

// appShellHint says what an app's shell takes: the platform's 403 does not.
const appShellHint = "an app's shell takes Developer Plus outside production, Maintainer or Admin on production"

func (a *App) appSSH(args []string) error {
	fs := a.newFlags("apps ssh")
	odooShell := fs.Bool("shell", false, "open Odoo's shell (its Python shell on the app's database) instead of bash")
	namespace := fs.String("namespace", "", "look the app up in this namespace only")
	apps := resourceNamed("apps")
	narrow := narrowFlags(fs, apps, "<app>")
	fs.Usage = func() {
		fmt.Fprintf(a.stderr, "Usage: cw apps ssh <app> [--shell] [--namespace code]\n\n"+
			"Opens the app's shell from this machine, what the dashboard's app shell opens: bash in its\n"+
			"container, or with --shell Odoo's shell on its database. It takes Developer Plus outside\n"+
			"production, Maintainer or Admin on production. The shell is all it opens: a command after --\n"+
			"is refused.\n\n"+
			"cw signs in with a key of its own, made on this computer, and a certificate the platform signs\n"+
			"for it. The first time, cw opens a page in the browser and waits: approve this computer there\n"+
			"when the page shows the code cw prints. The certificate lasts as long as the setting of the\n"+
			"app's server says (15 minutes by default); cw keeps it per app and mode and asks again once it\n"+
			"runs out. The token needs whoami, apps.get and apps.ssh_certificate ticked.\n\n"+
			"Where several apps share the name, %s narrow which one it means.\n\nFlags:\n",
			joinFlags(narrowing(apps), "and"))
		fs.PrintDefaults()
	}
	own, command := splitCommand(args)
	positional, err := parseArgs(fs, own)
	if err != nil {
		return err
	}
	if len(positional) != 1 {
		fs.Usage()
		return usagef("name one app: cw apps ssh <id|name>")
	}
	if len(command) > 0 {
		return usagef("an app shell takes no command")
	}
	c, err := a.client()
	if err != nil {
		return err
	}
	id, app, err := a.resolveApp(c, positional[0], &writeFlags{namespace: *namespace}, narrow, output.Table{})
	if err != nil {
		return err
	}
	dir, err := a.sshDir()
	if err != nil {
		return err
	}
	login := sshLogin{dir: dir}
	if login.key, err = a.ownKey(c.Base, dir); err != nil {
		return err
	}
	mode, words := "shell", "the shell"
	if *odooShell {
		mode, words = "odoo", "the Odoo shell"
	}
	kept := "app-" + id + "-" + mode
	certificate, err := a.certificate(c, certificateRequest{
		command: "cw apps ssh",
		kept:    kept,
		path:    "/apps/" + id + "/ssh-certificate",
		body:    map[string]any{"mode": mode},
		hint:    appShellHint,
		signed: func(fresh sshCertificate) (string, error) {
			if fresh.Account != appShellAccount || fresh.Mode != mode {
				return "", fmt.Errorf("%s did not sign a certificate for %s of an app — it needs a newer platform version; cw did not sign in",
					c.Base, words)
			}
			return "for " + words + " of " + output.Text(app["name"]), nil
		},
	}, login)
	if err != nil {
		return err
	}
	// -t: the forced shell needs a terminal; no command, the certificate names it.
	return a.signIn(append([]string{"-t"}, sshArgs(login, kept, certificate)...), dir, kept, certificate)
}
