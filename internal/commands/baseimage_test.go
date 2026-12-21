package commands

import (
	"reflect"
	"strings"
	"testing"

	"github.com/kingswady/cwcli/internal/output"
)

var (
	// runsNow and newer are two builds of base-19.0, in full.
	runsNow = "sha256:" + strings.Repeat("a", 64)
	newer   = "sha256:bbbbbbbbbbbb" + strings.Repeat("c", 52)
	// offered is apps.get's base_image of an app Update Base Image may move now.
	offered = map[string]any{
		"tag": "base-19.0", "digest": runsNow, "moved_at": "2026-12-01T09:30:00Z",
		"latest_digest": newer, "latest_at": "2026-12-20T03:00:00Z",
		"offer": newer, "refusal": nil, "waits_for": nil,
	}
)

// onBase is app with its base_image block, changed by the keys of changes.
func onBase(app map[string]any, changes map[string]any) map[string]any {
	block := map[string]any{}
	for key, value := range offered {
		block[key] = value
	}
	for key, value := range changes {
		block[key] = value
	}
	with := map[string]any{"base_image": block}
	for key, value := range app {
		with[key] = value
	}
	return with
}

// baseImageAPI answers the apps, app id's read as app, and the move with reply.
func baseImageAPI(t *testing.T, id string, app map[string]any, reply answer, more map[string][]answer) (*writeAPI, func(bool, string) *harness) {
	t.Helper()
	answers := map[string][]answer{"GET /apps/" + id: {ok(200, app)}}
	for key, list := range more {
		answers[key] = list
	}
	return updatesAPI(t, "/apps/"+id+"/update-base-image", reply, answers)
}

func TestUpdateBaseImageShowsTheMoveAndSendsTheBuildShown(t *testing.T) {
	api, harnessFor := baseImageAPI(t, "7", onBase(stagingApp, nil), started, nil)
	h := harnessFor(true, "y\n")
	if code := h.run("apps", "update-base-image", "shop"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.stderr)
	}
	question := "Update the base image of shop: base-19.0 sha256:aaaaaaaaaaaa → sha256:bbbbbbbbbbbb (Shop / staging)? " +
		"Its code and modules stay as they are: it is rebuilt and restarted behind the maintenance page. [y/N]"
	if !strings.Contains(h.stderr.String(), question) {
		t.Errorf("asked %q, want %q", h.stderr, question)
	}
	if len(api.posts) != 1 || !reflect.DeepEqual(api.posts[0].body, map[string]any{"build": newer}) {
		t.Errorf("posts %+v, want the build shown, in full", api.posts)
	}
	if !strings.Contains(h.stdout.String(), "Base image update of shop started: run 41977.") {
		t.Errorf("stdout %q", h.stdout)
	}
	if !strings.Contains(h.stderr.String(), "Follow it: cw runs show 41977") {
		t.Errorf("no follow hint: %q", h.stderr)
	}
	// No is no move.
	h = harnessFor(true, "n\n")
	if code := h.run("apps", "update-base-image", "shop"); code != 1 || !strings.Contains(h.stderr.String(), "nothing was changed") {
		t.Errorf("n: exit %d: %s", code, h.stderr)
	}
	if len(api.posts) != 1 {
		t.Errorf("a no sent something: %+v", api.posts)
	}
}

func TestAProductionBaseImageMoveIsConfirmedByItsName(t *testing.T) {
	api, harnessFor := baseImageAPI(t, "8", onBase(productionApp, nil), started, nil)
	h := harnessFor(true, "y\n")
	if code := h.run("apps", "update-base-image", "erp"); code != 1 || len(api.posts) != 0 {
		t.Fatalf("y is not the name: exit %d, posts %+v", code, api.posts)
	}
	want := "Update the base image of erp: base-19.0 sha256:aaaaaaaaaaaa → sha256:bbbbbbbbbbbb (ERP / production) — " +
		"a production app. Its code and modules stay as they are: it is rebuilt and restarted behind the maintenance page. " +
		"Type erp to go on:"
	if !strings.Contains(h.stderr.String(), want) {
		t.Errorf("asked %q, want %q", h.stderr, want)
	}
	h = harnessFor(true, "erp\n")
	if code := h.run("apps", "update-base-image", "erp"); code != 0 || len(api.posts) != 1 {
		t.Errorf("exit %d, posts %+v: %s", code, api.posts, h.stderr)
	}
}

func TestUpdateBaseImageWaitFollowsTheRun(t *testing.T) {
	_, harnessFor := baseImageAPI(t, "7", onBase(stagingApp, nil), started, map[string][]answer{
		"GET /runs/41977": {
			run("running", false, step("Update base image", "running", "")),
			run("done", false, step("Update base image", "successful", "")),
		},
	})
	h := harnessFor(false, "")
	if code := h.run("apps", "update-base-image", "shop", "--yes", "--wait"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.stderr)
	}
	for _, want := range []string{"Base image update of shop started: run 41977.", "1. Update base image  successful", "Run 41977 done."} {
		if !strings.Contains(h.stdout.String(), want) {
			t.Errorf("missing %q in\n%s", want, h.stdout)
		}
	}
}

func TestWithoutABuildToMoveToItSaysWhyAndSendsNothing(t *testing.T) {
	for _, c := range []struct {
		changes map[string]any
		says    string
	}{
		{map[string]any{"digest": nil, "offer": nil, "refusal": "unrecorded"},
			"shop cannot move to a newer base image now. Not recorded yet: its next Deploy or Update records the build it runs."},
		{map[string]any{"offer": nil, "refusal": "order", "waits_for": "development"},
			"Waits for an earlier environment: a development app of this project runs the newer build first."},
		{map[string]any{"offer": nil, "refusal": "order", "waits_for": "staging"},
			"Waits for an earlier environment: a staging app of this project runs the newer build first."},
		{map[string]any{"offer": nil, "refusal": "newest", "latest_digest": runsNow},
			"Runs the newest: there is no newer build to move to."},
		{map[string]any{"offer": nil, "refusal": "unknown", "latest_digest": nil},
			"Newest not known yet: the platform asks the registry once a day."},
		{map[string]any{"tag": nil, "digest": nil, "offer": nil, "refusal": "unsupported"},
			"Not on Docker: Update Base Image takes an app run in Docker on a base image."},
		{map[string]any{"offer": nil, "refusal": "undeployed"}, "Not deployed: deploy it first."},
		// A reason this cw does not know yet.
		{map[string]any{"offer": nil, "refusal": "later"}, "There is no newer build to move to now."},
	} {
		api, harnessFor := baseImageAPI(t, "7", onBase(stagingApp, c.changes), started, nil)
		for _, args := range [][]string{{"--yes"}, {}} {
			h := harnessFor(true, "y\n")
			if code := h.run(append([]string{"apps", "update-base-image", "shop"}, args...)...); code != 1 {
				t.Errorf("%v %v: exit %d, want 1 (%s)", c.changes, args, code, h.stderr)
			}
			if !strings.Contains(h.stderr.String(), c.says) || strings.Contains(h.stderr.String(), "[y/N]") {
				t.Errorf("%v %v: stderr %q, want %q and no question", c.changes, args, h.stderr, c.says)
			}
		}
		if len(api.posts) != 0 {
			t.Errorf("%v: sent %+v", c.changes, api.posts)
		}
	}
}

func TestBuildPinsTheBuildYouSaw(t *testing.T) {
	for _, c := range []struct {
		build string
		code  int
		says  string
		sent  bool
	}{
		{newer, 0, "", true},
		{"sha256:bbbbbbbbbbbb", 0, "", true}, // as cw apps show gives it: the full one is sent
		{"sha256:dddddddddddd", 1, "shop would move to build sha256:bbbbbbbbbbbb now, not to sha256:dddddddddddd: " +
			"look again with cw apps show shop", false},
		{"latest", 2, `--build is a build as cw apps show gives it, sha256: and its hex digits, not "latest"`, false},
		{"sha256:bbbbbb", 2, "--build is a build as cw apps show gives it", false},
		{"sha256:BBBBBBBBBBBB", 2, "--build is a build as cw apps show gives it", false},
	} {
		api, harnessFor := baseImageAPI(t, "7", onBase(stagingApp, nil), started, nil)
		h := harnessFor(false, "")
		if code := h.run("apps", "update-base-image", "shop", "--build", c.build, "--yes"); code != c.code {
			t.Errorf("--build %s: exit %d, want %d (%s)", c.build, code, c.code, h.stderr)
		}
		if !strings.Contains(h.stderr.String(), c.says) {
			t.Errorf("--build %s: stderr %q, want %q", c.build, h.stderr, c.says)
		}
		switch {
		case c.sent && (len(api.posts) != 1 || api.posts[0].body["build"] != newer):
			t.Errorf("--build %s: posts %+v, want the offer in full", c.build, api.posts)
		case !c.sent && len(api.posts) != 0:
			t.Errorf("--build %s: sent %+v", c.build, api.posts)
		}
	}
}

func TestUpdateBaseImageRefusalsSayWhatToDo(t *testing.T) {
	for _, c := range []struct {
		reply answer
		says  []string
	}{
		{refuse(409, "base_image_held", "shop would move to build sha256:dddddddddddd now, not to the one shown: look again.", "changed"),
			[]string{"not to the one shown", "the platform offers another build now: run the command again to see which"}},
		{refuse(409, "base_image_held", "A staging app of this project runs the newer build of base-19.0 first.", "order"),
			[]string{"runs the newer build of base-19.0 first", "the earlier environment's app moves first"}},
		{refuse(409, "base_image_held", "shop already runs the newest build of base-19.0.", "newest"),
			[]string{"already runs the newest build"}},
		// The platform's words say what comes next: cw adds nothing.
		{refuse(409, "base_image_held", "No base image build is recorded for shop yet: its next Deploy or Update records it.",
			"unrecorded"), []string{"cw: No base image build is recorded for shop yet: its next Deploy or Update records it.\n"}},
		{refuse(409, "base_image_held", "The newest build of base-19.0 is not known yet: the platform asks its registry once a day.",
			"unknown"), []string{"cw: The newest build of base-19.0 is not known yet: the platform asks its registry once a day.\n"}},
		{refuse(409, "in_progress", "Cannot move the base image while 'Update' is running.", ""),
			[]string{"wait until it ends, then run this again"}},
		{refuse(409, "upgrade_standby", "The app waits for its version upgrade to switch.", ""),
			[]string{"finish or cancel it in the dashboard first"}},
		{refuse(409, "not_deployed", "The app must be deployed to move its base image.", ""),
			[]string{"must be deployed"}},
	} {
		_, harnessFor := baseImageAPI(t, "7", onBase(stagingApp, nil), c.reply, nil)
		h := harnessFor(false, "")
		if code := h.run("apps", "update-base-image", "shop", "--yes"); code != 1 {
			t.Errorf("%v: exit %d, want 1", c.reply.body, code)
		}
		for _, want := range c.says {
			if !strings.Contains(h.stderr.String(), want) {
				t.Errorf("stderr %q, want %q", h.stderr, want)
			}
		}
	}
}

func TestAPlatformWithoutBaseImagesDoesNotOfferTheMove(t *testing.T) {
	// apps.get without base_image: nothing is asked or sent.
	api, harnessFor := baseImageAPI(t, "7", stagingApp, started, nil)
	h := harnessFor(true, "y\n")
	if code := h.run("apps", "update-base-image", "shop"); code != 1 {
		t.Errorf("exit %d: %s", code, h.stderr)
	}
	if want := "does not offer cw apps update-base-image yet — it needs a newer platform version"; !strings.Contains(h.stderr.String(), want) {
		t.Errorf("stderr %q, want %q", h.stderr, want)
	}
	if len(api.posts) != 0 || strings.Contains(h.stderr.String(), "[y/N]") {
		t.Errorf("asked or sent: %q, %+v", h.stderr, api.posts)
	}
}

func TestUpdateBaseImageMistakesAreRefusedBeforeAnything(t *testing.T) {
	api, harnessFor := baseImageAPI(t, "7", onBase(stagingApp, nil), started, nil)
	for _, c := range []struct {
		args []string
		says string
	}{
		{[]string{"apps", "update-base-image"}, "name one app: cw apps update-base-image <id|name>"},
		{[]string{"apps", "update-base-image", "shop", "erp", "--yes"}, "name one app"},
		{[]string{"apps", "update-base-image", "shop"}, "pass --yes to do it without asking"},
		{[]string{"apps", "update-base-image", "shop", "--json", "--wait", "--yes"}, "--json prints the platform's answer"},
	} {
		h := harnessFor(false, "")
		if code := h.run(c.args...); code != 2 {
			t.Errorf("%v: exit %d, want 2 (%s)", c.args, code, h.stderr)
		}
		if !strings.Contains(h.stderr.String(), c.says) {
			t.Errorf("%v: stderr %q, want %q", c.args, h.stderr, c.says)
		}
	}
	if len(api.posts) != 0 {
		t.Errorf("a mistake sent something: %+v", api.posts)
	}
	// The same mistake is the same answer whatever the app: found before it is read.
	_, harnessFor = baseImageAPI(t, "7", onBase(stagingApp, map[string]any{"offer": nil, "refusal": "newest"}), started, nil)
	h := harnessFor(false, "")
	if code := h.run("apps", "update-base-image", "shop", "--json", "--wait", "--yes"); code != 2 ||
		!strings.Contains(h.stderr.String(), "--json prints the platform's answer") {
		t.Errorf("no offer, --json --wait: exit %d: %s", code, h.stderr)
	}
}

func TestUpdateBaseImageJSONIsThePlatformsAnswer(t *testing.T) {
	_, harnessFor := baseImageAPI(t, "7", onBase(stagingApp, nil), started, nil)
	h := harnessFor(false, "")
	if code := h.run("apps", "update-base-image", "shop", "--yes", "--json"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.stderr)
	}
	if !strings.Contains(h.stdout.String(), `"run_id": 41977`) {
		t.Errorf("stdout %q", h.stdout)
	}
}

func TestUpdateBaseImageCompletesAndIsInTheHelpAndReference(t *testing.T) {
	h := newHarness(t, nil)
	for words, want := range map[string][]string{
		"apps update-base-image shop --bu|": {"--build"},
		"apps update-base-image shop --wa|": {"--wait"},
		"apps update-base-image shop --te|": nil, // no build options: it takes the app's own
	} {
		typed := strings.Fields(strings.TrimSuffix(words, "|"))
		if got := h.app.candidates(typed); !reflect.DeepEqual(got, want) {
			t.Errorf("%q: %v, want %v", words, got, want)
		}
	}
	h.run("help")
	if !strings.Contains(h.stdout.String(), "cw apps update-base-image <app> [--wait]") {
		t.Errorf("not in the help:\n%s", h.stdout)
	}
	var command refCommand
	for _, c := range readReference(t).Commands {
		if c.Name == "apps update-base-image" {
			command = c
		}
	}
	if command.Group != "Change" || command.Summary != "Move an app to a newer build of its base image" ||
		!strings.HasPrefix(command.Usage, "cw apps update-base-image <app>") || command.Description == "" {
		t.Fatalf("reference: %+v", command)
	}
	if len(command.Examples) != 1 || command.Examples[0] != "cw apps update-base-image <app> [--wait]" {
		t.Errorf("examples %v", command.Examples)
	}
	flags := map[string]refFlag{}
	for _, f := range command.Flags {
		flags[f.Name] = f
	}
	if flags["build"].Value != "build" || flags["yes"].Usage == "" || flags["wait"].Usage == "" {
		t.Errorf("flags %+v", command.Flags)
	}
}

// detailRow is the value cw apps show printed for title, and whether it printed the row.
func detailRow(out, title string) (string, bool) {
	for _, line := range strings.Split(out, "\n") {
		if value, ok := strings.CutPrefix(line, title+":"); ok {
			return strings.TrimSpace(value), true
		}
	}
	return "", false
}

func TestAppShowSaysItsBaseImage(t *testing.T) {
	for _, c := range []struct {
		name    string
		changes map[string]any
		rows    map[string]string // title → value; "" is a row left out
	}{
		{"a newer build offered", nil, map[string]string{
			"Base image":        "base-19.0",
			"Base image build":  "sha256:aaaaaaaaaaaa, since " + output.LocalTime("2026-12-01T09:30:00Z"),
			"Newest build":      "sha256:bbbbbbbbbbbb, seen " + output.LocalTime("2026-12-20T03:00:00Z"),
			"Update base image": "to sha256:bbbbbbbbbbbb now: cw apps update-base-image shop",
		}},
		{"not recorded yet", map[string]any{"digest": nil, "moved_at": nil, "offer": nil, "refusal": "unrecorded"}, map[string]string{
			"Base image":        "base-19.0",
			"Base image build":  "not recorded yet: its next Deploy or Update records it",
			"Update base image": "Not recorded yet: its next Deploy or Update records the build it runs",
		}},
		{"waits for staging", map[string]any{"offer": nil, "refusal": "order", "waits_for": "staging"}, map[string]string{
			"Update base image": "Waits for an earlier environment: a staging app of this project runs the newer build first",
		}},
		{"newest not known", map[string]any{"latest_digest": nil, "latest_at": nil, "offer": nil, "refusal": "unknown"}, map[string]string{
			"Newest build":      "not known yet: the platform asks the registry once a day",
			"Update base image": "Newest not known yet: the platform asks the registry once a day",
		}},
		{"on no base image", map[string]any{"tag": nil, "digest": nil, "latest_digest": nil, "offer": nil, "refusal": "unsupported"},
			map[string]string{
				"Base image":        "none: the app does not run in Docker on a base image",
				"Base image build":  "",
				"Newest build":      "",
				"Update base image": "",
			}},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t, fakeAPI(t, map[string]any{"/apps/7": onBase(stagingApp, c.changes)}))
			if code := h.run("apps", "show", "7"); code != 0 {
				t.Fatalf("exit %d: %s", code, h.stderr)
			}
			for title, want := range c.rows {
				got, printed := detailRow(h.stdout.String(), title)
				if want == "" && printed {
					t.Errorf("%s: printed %q, want the row left out", title, got)
				}
				if want != "" && got != want {
					t.Errorf("%s: %q, want %q in\n%s", title, got, want, h.stdout)
				}
			}
		})
	}
}
