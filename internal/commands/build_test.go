package commands

import (
	"reflect"
	"strings"
	"testing"
)

func TestUpdateSendsThisRunsBuildOptionsOnlyWhenAFlagSaysSo(t *testing.T) {
	cases := []struct {
		args  []string
		typed string
		ask   string
		body  map[string]any
	}{
		{[]string{"apps", "update", "shop", "--tests", "--test-tags", "/sale,-slow", "--coverage", "--hold"}, "y\n",
			"Update shop: pull the latest code, rebuild and update the modules the pull changed, running its tests (/sale,-slow), " +
				"measuring their coverage, holding the update until the tests pass (Shop / staging)? [y/N]",
			map[string]any{"quick": false, "modules": "changed", "tests": true, "test_tags": "/sale,-slow", "coverage": true,
				"hold_update": true}},
		{[]string{"apps", "update", "shop", "--test-tags", "/sale"}, "y\n",
			"Update shop: pull the latest code, rebuild and update the modules the pull changed, running its tests (/sale) (Shop / staging)?",
			map[string]any{"quick": false, "modules": "changed", "tests": true, "test_tags": "/sale"}},
		// --hold alone: the app's own tests decide whether there is anything to hold, which the platform knows.
		{[]string{"apps", "update", "shop", "--hold"}, "y\n",
			"Update shop: pull the latest code, rebuild and update the modules the pull changed, holding the update until " +
				"the tests pass (Shop / staging)? [y/N]",
			map[string]any{"quick": false, "modules": "changed", "hold_update": true}},
		{[]string{"apps", "update", "shop", "--tests", "--no-hold"}, "y\n",
			"Update shop: pull the latest code, rebuild and update the modules the pull changed, running its tests, going on " +
				"with the update whatever the tests say (Shop / staging)? [y/N]",
			map[string]any{"quick": false, "modules": "changed", "tests": true, "hold_update": false}},
		// The tests off, there is nothing to hold: no hold words, as the platform's MCP asks it.
		{[]string{"apps", "update", "shop", "--no-tests", "--no-coverage", "--no-hold", "--no-clean-database"}, "y\n",
			"Update shop: pull the latest code, rebuild and update the modules the pull changed, without its tests " +
				"(Shop / staging)? [y/N]",
			map[string]any{"quick": false, "modules": "changed", "tests": false, "coverage": false, "hold_update": false,
				"clean_database": false}},
		// Off is no test and no hold: production takes it.
		{[]string{"apps", "update", "erp", "--no-hold", "--no-tests"}, "erp\n",
			"Update erp: pull the latest code, rebuild and update the modules the pull changed, without its tests, after a " +
				"backup (ERP / production) — a production app.",
			map[string]any{"quick": false, "modules": "changed", "tests": false, "hold_update": false}},
	}
	for _, c := range cases {
		t.Run(strings.Join(c.args, " "), func(t *testing.T) {
			path := "/apps/7/update"
			if c.args[2] == "erp" {
				path = "/apps/8/update"
			}
			api, harnessFor := updatesAPI(t, path, started, nil)
			h := harnessFor(true, c.typed)
			if code := h.run(c.args...); code != 0 {
				t.Fatalf("exit %d: %s", code, h.stderr)
			}
			if !strings.Contains(h.stderr.String(), c.ask) {
				t.Errorf("asked %q, want %q", h.stderr, c.ask)
			}
			if len(api.posts) != 1 || !reflect.DeepEqual(api.posts[0].body, c.body) {
				t.Errorf("posts %+v, want body %v", api.posts, c.body)
			}
		})
	}
}

func TestACleanDatabaseIsConfirmedByTypingTheAppsName(t *testing.T) {
	question := "Update shop: pull the latest code, rebuild, drop its database and install it again (Shop / staging)? " +
		"Everything in its database is lost. Type shop to go on:"
	wantBody := map[string]any{"quick": false, "modules": "changed", "clean_database": true, "confirm_name": "shop"}
	for _, c := range []struct {
		name     string
		terminal bool
		typed    string
		args     []string
		asked    bool
	}{
		{"typed in a terminal", true, "shop\n", nil, true},
		{"--yes does not stand in for the name", true, "shop\n", []string{"--yes"}, true},
		{"--confirm types it ahead, from a script", false, "", []string{"--confirm", "shop"}, false},
		{"--confirm with --yes", false, "", []string{"--confirm", "shop", "--yes"}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			api, harnessFor := updatesAPI(t, "/apps/7/update", started, nil)
			h := harnessFor(c.terminal, c.typed)
			args := append([]string{"apps", "update", "shop", "--clean-database"}, c.args...)
			if code := h.run(args...); code != 0 {
				t.Fatalf("exit %d: %s", code, h.stderr)
			}
			if asked := strings.Contains(h.stderr.String(), question); asked != c.asked {
				t.Errorf("asked %v, want %v: %q", asked, c.asked, h.stderr)
			}
			if strings.Contains(h.stderr.String(), "[y/N]") {
				t.Errorf("asked y/N as well: %q", h.stderr)
			}
			if len(api.posts) != 1 || !reflect.DeepEqual(api.posts[0].body, wantBody) {
				t.Errorf("posts %+v, want body %v", api.posts, wantBody)
			}
		})
	}
}

func TestACleanDatabaseIsNeverSentWithoutTheAppsName(t *testing.T) {
	for _, c := range []struct {
		name     string
		terminal bool
		typed    string
		args     []string
		code     int
		says     string
	}{
		{"y is not the name", true, "y\n", nil, 1, "nothing was changed"},
		{"nothing typed", true, "", nil, 1, "nothing was changed"},
		{"a script with --yes only", false, "", []string{"--yes"}, 2, "from a script, add --confirm shop"},
		{"a script without --yes", false, "", nil, 2, "from a script, add --confirm shop"},
		{"--confirm another name", false, "", []string{"--confirm", "erp"}, 2, `--confirm "erp" is not the app's name`},
	} {
		t.Run(c.name, func(t *testing.T) {
			api, harnessFor := updatesAPI(t, "/apps/7/update", started, nil)
			h := harnessFor(c.terminal, c.typed)
			args := append([]string{"apps", "update", "shop", "--clean-database"}, c.args...)
			if code := h.run(args...); code != c.code {
				t.Errorf("exit %d, want %d: %s", code, c.code, h.stderr)
			}
			if !strings.Contains(h.stderr.String(), c.says) {
				t.Errorf("stderr %q, want %q", h.stderr, c.says)
			}
			if len(api.posts) != 0 {
				t.Errorf("sent without the name: %+v", api.posts)
			}
		})
	}
}

func TestBuildFlagMistakesAreRefusedBeforeAnything(t *testing.T) {
	api, harnessFor := updatesAPI(t, "/apps/7/update", started, nil)
	for _, c := range []struct {
		args []string
		says string
	}{
		{[]string{"shop", "--tests", "--no-tests"}, "--tests and --no-tests cannot both be given"},
		{[]string{"shop", "--clean-database", "--no-clean-database", "--confirm", "shop"}, "cannot both be given"},
		{[]string{"shop", "--hold", "--no-hold"}, "--hold and --no-hold cannot both be given"},
		{[]string{"shop", "--quick", "--tests"}, "a quick update runs no tests, coverage or clean database"},
		{[]string{"shop", "--quick", "--hold"}, "--quick takes no build options"},
		{[]string{"shop", "--quick", "--no-hold"}, "(leave out --no-hold, or --quick)"},
		{[]string{"shop", "--coverage", "--no-tests"}, "coverage runs only with tests"},
		{[]string{"shop", "--hold", "--no-tests"}, "--hold cannot go with --no-tests"},
		{[]string{"shop", "--test-tags", "/sale", "--no-tests"}, "--test-tags names the tests to run"},
		{[]string{"shop", "--test-tags", "/sale;rm -rf"}, `not "/sale;rm -rf"`},
		// The platform reads an empty value as not given: the app's own tags, never every test.
		{[]string{"shop", "--test-tags="}, "--test-tags is empty, which the platform reads as not given"},
		{[]string{"shop", "--test-tags", " "}, "or leave it out for the app's own tags"},
		{[]string{"shop", "--confirm", "shop"}, "--confirm goes with --clean-database"},
		{[]string{"erp", "--tests"}, "never on production"},
		{[]string{"erp", "--test-tags", "/sale"}, "never on production"},
		{[]string{"erp", "--coverage"}, "never on production"},
		{[]string{"erp", "--clean-database", "--confirm", "erp"}, "never on production"},
		// A hold on production would hold nothing: it runs no tests.
		{[]string{"erp", "--hold"}, "never on production: tests, the hold until they pass"},
	} {
		h := harnessFor(false, "")
		args := append(append([]string{"apps", "update"}, c.args...), "--yes")
		if code := h.run(args...); code != 2 {
			t.Errorf("%v: exit %d, want 2 (%s)", c.args, code, h.stderr)
		}
		if !strings.Contains(h.stderr.String(), c.says) {
			t.Errorf("%v: stderr %q, want %q", c.args, h.stderr, c.says)
		}
	}
	if len(api.posts) != 0 {
		t.Errorf("a mistake sent something: %+v", api.posts)
	}
}

// Nothing sends pull_base_image any more: a platform refuses it, and the base
// image moves with cw apps update-base-image.
func TestAnUpdateNeverSendsTheBaseImage(t *testing.T) {
	api, harnessFor := updatesAPI(t, "/apps/7/update", started, nil)
	for _, args := range [][]string{
		{"apps", "update", "shop", "--yes"},
		{"apps", "update", "shop", "--tests", "--hold", "--coverage", "--yes"},
		{"apps", "update", "shop", "--quick", "--yes"},
	} {
		if code := harnessFor(false, "").run(args...); code != 0 {
			t.Errorf("%v: exit %d", args, code)
		}
	}
	for _, sent := range api.posts {
		if _, ok := sent.body["pull_base_image"]; ok {
			t.Errorf("sent pull_base_image: %v", sent.body)
		}
	}
	// cw 0.20.0's flags are gone: unknown, like any flag cw does not have.
	posted := len(api.posts)
	for _, flag := range []string{"--pull-base-image", "--no-pull-base-image"} {
		h := harnessFor(false, "")
		if code := h.run("apps", "update", "shop", flag, "--yes"); code == 0 ||
			!strings.Contains(h.stderr.String(), "flag provided but not defined: "+flag[1:]) {
			t.Errorf("%s: exit %d: %s", flag, code, h.stderr)
		}
	}
	if len(api.posts) != posted {
		t.Errorf("an unknown flag sent something: %+v", api.posts[posted:])
	}
	h := newHarness(t, nil)
	h.run("apps", "update", "-h")
	if help := h.stderr.String(); strings.Contains(help, "pull-base-image") || !strings.Contains(help, "--hold") ||
		!strings.Contains(help, "cw apps update-base-image moves it") {
		t.Errorf("help:\n%s", help)
	}
}

func TestAPlatformWithoutBuildOptionsSaysSo(t *testing.T) {
	older := refuse(400, "unknown_parameter", "Unknown parameter(s): coverage, tests", "")
	api, harnessFor := updatesAPI(t, "/apps/7/update", older, nil)
	h := harnessFor(false, "")
	if code := h.run("apps", "update", "shop", "--tests", "--coverage", "--yes"); code != 1 {
		t.Errorf("exit %d: %s", code, h.stderr)
	}
	if want := "does not take the build options --tests, --coverage yet"; !strings.Contains(h.stderr.String(), want) {
		t.Errorf("stderr %q, want %q", h.stderr, want)
	}
	if len(api.posts) != 1 {
		t.Errorf("posts %+v", api.posts)
	}
	// One from before the hold takes the tests: it is the hold it refuses.
	beforeHold := refuse(400, "unknown_parameter", "Unknown parameter(s): hold_update", "")
	_, harnessForHold := updatesAPI(t, "/apps/7/update", beforeHold, nil)
	h = harnessForHold(false, "")
	if code := h.run("apps", "update", "shop", "--tests", "--no-hold", "--yes"); code != 1 {
		t.Errorf("exit %d: %s", code, h.stderr)
	}
	if want := "does not take the build option --no-hold yet: it needs a newer platform version"; !strings.Contains(h.stderr.String(), want) ||
		strings.Contains(h.stderr.String(), "--tests") {
		t.Errorf("stderr %q, want %q", h.stderr, want)
	}
	// Without them, the platform's own words: it is not about build options.
	h = harnessFor(false, "")
	if code := h.run("apps", "update", "shop", "--yes"); code != 2 {
		t.Errorf("exit %d: %s", code, h.stderr)
	}
	if strings.Contains(h.stderr.String(), "build options") || !strings.Contains(h.stderr.String(), "Unknown parameter(s)") {
		t.Errorf("stderr %q", h.stderr)
	}
}

func TestBuildFlagsCompleteAndAreInTheReference(t *testing.T) {
	h := newHarness(t, nil)
	for words, want := range map[string][]string{
		"apps update shop --clean|":      {"--clean-database"},
		"apps update shop --no-t|":       {"--no-tests"},
		"apps update shop --test-t|":     {"--test-tags"},
		"apps update shop --ho|":         {"--hold"},
		"apps update shop --no-h|":       {"--no-hold"},
		"apps update shop --pull|":       nil, // gone: cw apps update-base-image moves the base image
		"apps update shop --conf|":       {"--confirm"},
		"apps update-modules shop --te|": nil, // a module update runs none of them
	} {
		typed := strings.Fields(strings.TrimSuffix(words, "|"))
		if got := h.app.candidates(typed); !reflect.DeepEqual(got, want) {
			t.Errorf("%q: %v, want %v", words, got, want)
		}
	}
	flags := map[string]refFlag{}
	for _, command := range readReference(t).Commands {
		if command.Name != "apps update" {
			continue
		}
		for _, f := range command.Flags {
			flags[f.Name] = f
		}
	}
	for _, name := range []string{"tests", "no-tests", "test-tags", "hold", "no-hold", "coverage", "no-coverage",
		"clean-database", "no-clean-database", "confirm"} {
		if flags[name].Usage == "" {
			t.Errorf("--%s: not in the reference (%v)", name, flags[name])
		}
	}
	for _, gone := range []string{"pull-base-image", "no-pull-base-image"} {
		if _, listed := flags[gone]; listed {
			t.Errorf("--%s is still in the reference", gone)
		}
	}
	if flags["test-tags"].Value != "tags" || flags["confirm"].Value != "name" {
		t.Errorf("values %q, %q", flags["test-tags"].Value, flags["confirm"].Value)
	}
}
