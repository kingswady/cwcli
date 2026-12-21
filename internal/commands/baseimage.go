package commands

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/kingswady/cwcli/internal/output"
)

// cw apps update-base-image, and the base image in cw apps show (the
// platform's docs/specs/base-image-pinning.md). An app's image is built on one
// build of its base image (Python, its libraries, the start script), recorded
// by its last successful build; an update builds on that one again. Update
// Base Image moves the app to the build apps.get offers: the tag's newest in
// development, the newer build a development app of the project runs in
// staging, a staging app's in production. cw reads the offer first, asks, and
// sends that build, so the platform refuses when the app would now move to
// another (base_image_held, reason changed).

// buildPattern is a build as --build takes it: sha256: and at least the 12 hex
// characters cw shows, up to the full 64.
var buildPattern = regexp.MustCompile(`^sha256:[0-9a-f]{12,64}$`)

// baseImageWhy says why there is no build to move to (base_image.refusal), in
// the dashboard's words first. order takes the environment it waits for.
var baseImageWhy = map[string]string{
	"unsupported": "Not on Docker: Update Base Image takes an app run in Docker on a base image",
	"undeployed":  "Not deployed: deploy it first",
	"unrecorded":  "Not recorded yet: its next Deploy or Update records the build it runs",
	"unknown":     "Newest not known yet: the platform asks the registry once a day",
	"newest":      "Runs the newest: there is no newer build to move to",
	"order":       "Waits for an earlier environment: a %s app of this project runs the newer build first",
}

// baseImageHeld are the platform's base_image_held reasons that need what to do
// next (writeError); for the others its own words say it all.
var baseImageHeld = map[string]string{
	"changed": "the platform offers another build now: run the command again to see which",
	"order":   "the earlier environment's app moves first",
}

// shortDigest is a build as people read it, as the dashboard shows it:
// sha256: and its first 12 hex characters.
func shortDigest(value any) string {
	digest := output.Text(value)
	if strings.HasPrefix(digest, "sha256:") && len(digest) > 19 {
		return digest[:19]
	}
	return digest
}

// baseImage is the app's base_image block; nil from a platform without one.
func baseImage(app record) record {
	block, _ := app["base_image"].(record)
	return block
}

// whyNoMove is why the app may not move now, in a sentence.
func whyNoMove(block record) string {
	refusal := output.Text(block["refusal"])
	why, known := baseImageWhy[refusal]
	switch {
	case refusal == "order":
		waitsFor := output.Text(block["waits_for"])
		if waitsFor == "-" {
			waitsFor = "earlier"
		}
		return fmt.Sprintf(why, waitsFor)
	case known:
		return why
	}
	return "There is no newer build to move to now"
}

func (a *App) updateBaseImage(args []string) error {
	fs, opts := a.writeFlagSet("apps update-base-image")
	build := fs.String("build", "",
		"the `build` to move to, as cw apps show gives it (sha256:…): refused when the app would now move to another")
	narrow := narrowFlags(fs, resourceNamed("apps"), "<app>")
	fs.Usage = a.writeUsage(fs, "cw apps update-base-image <app> [flags]",
		"Moves the app to a newer build of its base image (Python, its libraries, the start script) —\n"+
			"what the dashboard's Update Base Image does. Its code and modules stay as they are: it is\n"+
			"rebuilt and restarted behind the maintenance page. Development takes the newest build,\n"+
			"staging the one a development app of the project runs, production a staging app's.\n"+
			"cw shows the build it runs and the one it moves to first; cw apps show says why when there is\n"+
			"none. With its tests on, in development and staging they run first on a copy of its database,\n"+
			"and with Hold the Update Until Tests Pass a failure holds the move. Refused while something\n"+
			"runs on it. --build pins the build you saw: refused when the app would now move to another.")
	positional, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if len(positional) != 1 {
		fs.Usage()
		return usagef("name one app: cw apps update-base-image <id|name>")
	}
	if *build != "" && !buildPattern.MatchString(*build) {
		return usagef("--build is a build as cw apps show gives it, sha256: and its hex digits, not %q", *build)
	}
	if err := jsonOrWait(opts); err != nil {
		return err
	}
	c, out, err := a.writeClient(opts)
	if err != nil {
		return err
	}
	id, app, err := a.resolveApp(c, positional[0], opts, narrow, out)
	if err != nil {
		return err
	}
	s := subjectOf(app, "name")
	block := baseImage(app)
	if block == nil {
		return fmt.Errorf("%s does not offer cw apps update-base-image yet — it needs a newer platform version", c.Base)
	}
	offer := output.Text(block["offer"])
	if offer == "-" {
		return fmt.Errorf("%s cannot move to a newer base image now. %s.", s.name, whyNoMove(block))
	}
	if *build != "" && !strings.HasPrefix(offer, *build) {
		return fmt.Errorf("%s would move to build %s now, not to %s: look again with cw apps show %s",
			s.name, shortDigest(offer), shortDigest(*build), s.name)
	}
	return a.runWrite(c, writeCommand{
		name: "cw apps update-base-image", action: baseImageAction(s.name, block),
		note:    "Its code and modules stay as they are: it is rebuilt and restarted behind the maintenance page.",
		path:    "/apps/" + id + "/update-base-image",
		body:    map[string]any{"build": offer},
		subject: s, opts: opts, started: startedLine("Base image update of " + s.name),
	}, out)
}

// baseImageAction is the question: the build the app runs now → the one it moves to.
func baseImageAction(app string, block record) string {
	from := shortDigest(block["digest"])
	if from == "-" {
		from = "the build it runs"
	}
	tag := ""
	if text := output.Text(block["tag"]); text != "-" {
		tag = text + " "
	}
	return fmt.Sprintf("Update the base image of %s: %s%s → %s", app, tag, from, shortDigest(block["offer"]))
}

// The base image in cw apps show: each row is left out by a platform that
// sends no base_image, and the rows after the first by an app on none.

func baseImageTag(r record) any {
	block := baseImage(r)
	switch {
	case block == nil:
		return nil
	case output.Text(block["refusal"]) == "unsupported":
		return "none: the app does not run in Docker on a base image"
	}
	return block["tag"]
}

// onBaseImage is the block of an app built on a base image, else nil.
func onBaseImage(r record) record {
	block := baseImage(r)
	if block == nil || output.Text(block["refusal"]) == "unsupported" {
		return nil
	}
	return block
}

func baseImageBuild(r record) any {
	block := onBaseImage(r)
	switch {
	case block == nil:
		return nil
	case output.Text(block["digest"]) == "-":
		return "not recorded yet: its next Deploy or Update records it"
	}
	if since := output.LocalTime(block["moved_at"]); since != "-" {
		return shortDigest(block["digest"]) + ", since " + since
	}
	return shortDigest(block["digest"])
}

func baseImageNewest(r record) any {
	block := onBaseImage(r)
	switch {
	case block == nil:
		return nil
	case output.Text(block["latest_digest"]) == "-":
		return "not known yet: the platform asks the registry once a day"
	}
	if seen := output.LocalTime(block["latest_at"]); seen != "-" {
		return shortDigest(block["latest_digest"]) + ", seen " + seen
	}
	return shortDigest(block["latest_digest"])
}

// baseImageMove is whether Update Base Image may move the app now: the build, or why not.
func baseImageMove(r record) any {
	block := onBaseImage(r)
	switch {
	case block == nil:
		return nil
	case output.Text(block["offer"]) == "-":
		return whyNoMove(block)
	}
	return fmt.Sprintf("to %s now: cw apps update-base-image %s", shortDigest(block["offer"]), output.Text(r["name"]))
}
