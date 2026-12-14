package commands

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"regexp"
	"strings"

	"github.com/kingswady/cwcli/internal/platform"
)

// An update's build options, for that run only (the platform's
// docs/specs/build-options.md): its Odoo tests, their coverage, a clean
// database and the newest base image. One left out is the app's own setting,
// and the app keeps its settings whatever a run asks. The platform holds the
// limits; cw refuses before asking what it can tell is wrong (production, a
// quick update, flags that contradict each other), and never sends a clean
// database without the app's name typed for it.

// testTagsPattern is what the platform takes as Odoo's --test-tags: they reach a shell.
var testTagsPattern = regexp.MustCompile(`^[A-Za-z0-9_.:/+*, -]*$`)

// toggle is a pair of flags, --x and --no-x: on or off for this run, or the
// app's own when neither is given.
type toggle struct {
	key     string // the platform's parameter
	name    string // the flag: --name and --no-name
	on, off bool
}

func (t *toggle) define(fs *flag.FlagSet, on, off string) {
	fs.BoolVar(&t.on, t.name, false, on)
	fs.BoolVar(&t.off, "no-"+t.name, false, off)
}

func (t *toggle) given() bool { return t.on || t.off }

// word is the flag given, "--tests" or "--no-tests", else "".
func (t *toggle) word() string {
	switch {
	case t.on:
		return "--" + t.name
	case t.off:
		return "--no-" + t.name
	}
	return ""
}

// tagsFlag is --test-tags; set tells one given empty, which is refused: the
// platform reads an empty value as not given, the app's own tags, never every test.
type tagsFlag struct {
	value string
	set   bool
}

func (f *tagsFlag) String() string { return f.value }

func (f *tagsFlag) Set(value string) error {
	f.value, f.set = value, true
	return nil
}

type buildFlags struct {
	tests, coverage, clean, pull toggle
	tags                         tagsFlag
	confirm                      string // the app's name, typed ahead for a clean database
}

func buildFlagSet(fs *flag.FlagSet) *buildFlags {
	b := &buildFlags{
		tests:    toggle{key: "tests", name: "tests"},
		coverage: toggle{key: "coverage", name: "coverage"},
		clean:    toggle{key: "clean_database", name: "clean-database"},
		pull:     toggle{key: "pull_base_image", name: "pull-base-image"},
	}
	b.tests.define(fs, "run the app's Odoo tests with the module update, this run only (never on production)",
		"run no tests this time, whatever the app's own setting")
	fs.Var(&b.tags, "test-tags", "the tests to run, as Odoo's --test-tags: `tags` such as /sale,-slow (implies --tests; left out: the app's own tags)")
	b.coverage.define(fs, "measure what the tests cover of the app's own code (with tests only; never on production)",
		"measure no coverage this time")
	b.clean.define(fs, "drop the app's database and install it again, this run only: development and staging; asks you to type the app's name",
		"keep the database this time, also where the app's own setting empties it")
	b.pull.define(fs, "pull the newest base image (Python, libraries, start script) even when the server has it",
		"use the base image the server has, pulled only when it has none")
	fs.StringVar(&b.confirm, "confirm", "", "the app's `name`, typed ahead for --clean-database (from a script)")
	return b
}

func (b *buildFlags) toggles() []*toggle {
	return []*toggle{&b.tests, &b.coverage, &b.clean, &b.pull}
}

// words are the build flags given, as typed: --tests, --test-tags, --coverage,
// --clean-database, --pull-base-image (or their --no-), in that order.
func (b *buildFlags) words() []string {
	var given []string
	for _, t := range b.toggles() {
		if word := t.word(); word != "" {
			given = append(given, word)
		}
		if t == &b.tests && b.tags.set {
			given = append(given, "--test-tags")
		}
	}
	return given
}

// check refuses what no app makes right, before anything is asked or sent.
func (b *buildFlags) check(quick bool) error {
	for _, t := range b.toggles() {
		if t.on && t.off {
			return usagef("--%s and --no-%s cannot both be given", t.name, t.name)
		}
	}
	if given := b.words(); quick && len(given) > 0 {
		return usagef("--quick takes no build options: a quick update runs no tests, coverage or clean database "+
			"and pulls no base image (leave out %s, or --quick)", given[0])
	}
	if b.tags.set && strings.TrimSpace(b.tags.value) == "" {
		return usagef("--test-tags is empty, which the platform reads as not given: name the tests to run " +
			"(such as /sale,-slow), or leave it out for the app's own tags")
	}
	if b.tags.set && !testTagsPattern.MatchString(b.tags.value) {
		return usagef("--test-tags takes Odoo's test tags (letters, digits, commas and _ - + . : / *), not %q", b.tags.value)
	}
	if b.tags.set && b.tests.off {
		return usagef("--test-tags names the tests to run: it cannot go with --no-tests")
	}
	if b.coverage.on && b.tests.off {
		return usagef("coverage runs only with tests: --coverage cannot go with --no-tests")
	}
	if b.confirm != "" && !b.clean.on {
		return usagef("--confirm goes with --clean-database: it is the app's name, typed for that")
	}
	return nil
}

// checkFor refuses what production never runs, as the platform would, before
// the app's name is asked for nothing.
func (b *buildFlags) checkFor(s subject) error {
	if s.production && (b.tests.on || b.tags.set || b.coverage.on || b.clean.on) {
		return usagef("never on production: tests, coverage and a clean database run in development and staging")
	}
	return nil
}

// add puts the options given in body; --test-tags asks for the tests too.
func (b *buildFlags) add(body map[string]any) map[string]any {
	for _, t := range b.toggles() {
		if t.given() {
			body[t.key] = t.on
		}
	}
	if b.tags.set {
		body["tests"] = true
		body["test_tags"] = b.tags.value
	}
	return body
}

// asked is what the run asks of its build, in the question — as the
// platform's MCP asks it.
func (b *buildFlags) asked() string {
	var parts []string
	switch {
	case b.tags.value != "":
		parts = append(parts, fmt.Sprintf("running its tests (%s)", b.tags.value))
	case b.tests.on:
		parts = append(parts, "running its tests")
	case b.tests.off:
		parts = append(parts, "without its tests")
	}
	if b.coverage.on {
		parts = append(parts, "measuring their coverage")
	}
	switch {
	case b.pull.on:
		parts = append(parts, "pulling the newest base image")
	case b.pull.off:
		parts = append(parts, "without a newer base image")
	}
	if len(parts) == 0 {
		return ""
	}
	return ", " + strings.Join(parts, ", ")
}

// typeName is the app's name, typed for a change that drops its database:
// asked in a terminal, or given ahead with --confirm from a script. --yes never
// stands in for it.
func (a *App) typeName(given, action string, s subject) (string, error) {
	if given != "" {
		if strings.TrimSpace(given) != s.name {
			return "", usagef("--confirm %q is not the app's name: type %s", given, s.name)
		}
		return s.name, nil
	}
	if !a.stdinIsTerminal() {
		return "", usagef("--clean-database drops the database of %s: from a script, add --confirm %s", s.name, s.name)
	}
	fmt.Fprintf(a.stderr, "%s%s? Everything in its database is lost. Type %s to go on: ", action, s.where(), s.name)
	line, _ := bufio.NewReader(a.stdin).ReadString('\n')
	if strings.TrimSpace(line) != s.name {
		return "", errCancelled
	}
	return s.name, nil
}

// buildOptionsRefused is a platform from before build options refusing them:
// unknown_parameter, and nothing was changed. given are the flags that sent them.
func buildOptionsRefused(c *platform.Client, given []string, err error) error {
	var refused *platform.APIError
	if len(given) == 0 || !errors.As(err, &refused) || refused.Code != "unknown_parameter" {
		return err
	}
	return fmt.Errorf("%s does not take build options yet (%s): it needs a newer platform version — nothing was changed",
		c.Base, strings.Join(given, ", "))
}
