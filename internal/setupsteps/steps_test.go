package setupsteps_test

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/cdn"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/setupsteps"
)

var allProviders = []cdn.Provider{
	cdn.ProviderCloudFront,
	cdn.ProviderCloudflare,
	cdn.ProviderFastly,
	cdn.ProviderAkamai,
	cdn.ProviderNone,
}

// Every publisher sees the console's four steps in the console's order: the
// business, the domain, the terms, and the two tasks of connecting the site,
// the discovery file and the edge package. A publisher on no supported network
// gets a different edge step, not a shorter path.
func TestEveryProviderGetsTheWholePath(t *testing.T) {
	t.Parallel()
	want := []string{"business", "domain", "terms", "manifest", "edge"}
	for _, provider := range allProviders {
		t.Run(string(provider), func(t *testing.T) {
			t.Parallel()
			got := setupsteps.For(provider, "publisher.example", nil)
			if len(got) != len(want) {
				t.Fatalf("steps = %d, want %d", len(got), len(want))
			}
			for i, id := range want {
				if got[i].ID != id {
					t.Fatalf("step %d is %q, want %q", i, got[i].ID, id)
				}
				if got[i].Title == "" || got[i].Summary == "" {
					t.Fatalf("step %q has no title or summary: %+v", id, got[i])
				}
			}
		})
	}
}

// The edge step is the one that depends on the network, and it must name the
// network the publisher actually runs.
func TestEdgeStepNamesTheDetectedNetwork(t *testing.T) {
	t.Parallel()
	cases := map[cdn.Provider]string{
		cdn.ProviderCloudFront: "CloudFront",
		cdn.ProviderCloudflare: "Cloudflare",
	}
	for provider, name := range cases {
		t.Run(string(provider), func(t *testing.T) {
			t.Parallel()
			step := edgeStep(t, setupsteps.For(provider, "publisher.example", nil))
			if step.Integration != "edge_package" {
				t.Fatalf("integration = %q, want the edge package path", step.Integration)
			}
			if !strings.Contains(step.Title, name) {
				t.Fatalf("title %q does not name %s", step.Title, name)
			}
			if len(step.Commands) == 0 {
				t.Fatal("the edge step carries no commands")
			}
			for _, c := range step.Commands {
				if c.Label == "" || (c.Run == "" && c.Expect == "") {
					t.Fatalf("a command is incomplete: %+v", c)
				}
			}
		})
	}
}

// A caller that reads only the edge step reads the step the whole path shows,
// so the wizard, the preview and anything else built on the step cannot
// disagree about what a network's publisher is told to do.
func TestEdgeStepIsTheEdgeStepOfThePath(t *testing.T) {
	t.Parallel()
	for _, provider := range slices.Concat(allProviders, []cdn.Provider{"someothercdn"}) {
		t.Run(string(provider), func(t *testing.T) {
			t.Parallel()
			got := setupsteps.EdgeStep(provider, "news.publisher.example")
			want := edgeStep(t, setupsteps.For(provider, "news.publisher.example", nil))
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("EdgeStep = %+v,\nwant the path's edge step %+v", got, want)
			}
		})
	}
}

// Every command of a step is either one a person runs or one that checks the
// step worked, never both and never neither, and each list keeps the data
// file's order. A command in the wrong list is a check shown as work to do, or
// a deployment step hidden from the person who has to do it.
func TestByHandAndChecksSplitEveryCommandOnce(t *testing.T) {
	t.Parallel()
	sawBoth := false
	for _, provider := range allProviders {
		step := setupsteps.EdgeStep(provider, "publisher.example")
		byHand, checks := step.ByHand(), step.Checks()
		if len(byHand)+len(checks) != len(step.Commands) {
			t.Fatalf("%s: %d by hand + %d checks, want the step's %d commands",
				provider, len(byHand), len(checks), len(step.Commands))
		}
		var hand, checked int
		for _, c := range step.Commands {
			switch {
			case c.Checked && checked < len(checks) && checks[checked] == c:
				checked++
			case !c.Checked && hand < len(byHand) && byHand[hand] == c:
				hand++
			default:
				t.Fatalf("%s: %q is not where its flag puts it, in the data file's order", provider, c.Label)
			}
		}
		sawBoth = sawBoth || (len(byHand) > 0 && len(checks) > 0)
	}
	if !sawBoth {
		t.Fatal("no network has both kinds of command, so this proved nothing")
	}
}

// The console asks every site the same questions, whatever network serves it,
// so every network that gets a package is handed the same checks, after the
// commands that deploy it. A check written for one network only would be one
// the console does not ask, and a check placed before the deployment would
// read as work to do first wherever the whole step is shown.
func TestEveryPackageNetworkEndsWithTheSameChecks(t *testing.T) {
	t.Parallel()
	var first []setupsteps.Command
	packages := 0
	for _, provider := range allProviders {
		step := setupsteps.EdgeStep(provider, "publisher.example")
		if step.Integration != setupsteps.IntegrationEdgePackage {
			continue
		}
		packages++
		checks := step.Checks()
		if len(checks) == 0 {
			t.Fatalf("%s: a package with no checks", provider)
		}
		if first == nil {
			first = checks
		} else if !slices.Equal(checks, first) {
			t.Fatalf("%s: the checks are %+v, want the ones every package network gets %+v; "+
				"they are written once, under package_checks", provider, checks, first)
		}
		checked := false
		for _, c := range step.Commands {
			if c.Checked {
				checked = true
			} else if checked {
				t.Fatalf("%s: %q comes after a check", provider, c.Label)
			}
		}
	}
	if packages < 2 {
		t.Fatalf("%d package network(s), so this compared nothing", packages)
	}
}

// Every variant has to declare its path, a variant with commands to run has to
// be a package, and every recognised network has to have a variant of its own
// rather than falling through to the "we could not tell" text.
func TestEveryNetworkDeclaresItsPath(t *testing.T) {
	t.Parallel()
	none := edgeStep(t, setupsteps.For(cdn.ProviderNone, "publisher.example", nil))
	for _, provider := range allProviders {
		path := setupsteps.For(provider, "publisher.example", nil)
		step := edgeStep(t, path)
		switch step.Integration {
		case setupsteps.IntegrationEdgePackage:
			if len(step.Commands) == 0 {
				t.Fatalf("%s: a package with nothing to run", provider)
			}
		case setupsteps.IntegrationContactUs:
			if len(step.Commands) != 0 {
				t.Fatalf("%s: a conversation with commands to run: %+v", provider, step.Commands)
			}
		default:
			t.Fatalf("%s: integration = %q, want edge_package or contact_us", provider, step.Integration)
		}
		if got := setupsteps.Integration(path); got != step.Integration {
			t.Fatalf("%s: Integration() = %q, want the edge step's %q", provider, got, step.Integration)
		}
		if provider != cdn.ProviderNone && step.Title == none.Title {
			t.Fatalf("%s has no variant of its own and fell through to the unrecognised-network text", provider)
		}
	}
}

// A site we could not identify routes to a conversation rather than to a
// package.
func TestNoNetworkRoutesToContactUs(t *testing.T) {
	t.Parallel()
	step := edgeStep(t, setupsteps.For(cdn.ProviderNone, "publisher.example", nil))
	if step.Integration != "contact_us" {
		t.Fatalf("integration = %q, want contact_us", step.Integration)
	}
	if len(step.Commands) != 0 {
		t.Fatalf("commands = %+v, want none: there is nothing to deploy yet", step.Commands)
	}
}

// A recognised network with no package is named, so the publisher reads that we
// know what serves their site, and is routed to the conversation with nothing
// to deploy. Fastly is one: the build script has presets for the Cloudflare and
// AWS runtimes only, so handing a Fastly publisher a deployment step would name
// a package that does not exist.
func TestARecognisedUnsupportedNetworkIsNamedAndRoutedToContactUs(t *testing.T) {
	t.Parallel()
	cases := map[cdn.Provider]string{
		cdn.ProviderFastly: "Fastly",
		cdn.ProviderAkamai: "Akamai",
	}
	for provider, name := range cases {
		t.Run(string(provider), func(t *testing.T) {
			t.Parallel()
			step := edgeStep(t, setupsteps.For(provider, "publisher.example", nil))
			if step.Integration != "contact_us" {
				t.Fatalf("integration = %q, want contact_us", step.Integration)
			}
			if !strings.Contains(step.Title, name) {
				t.Fatalf("title %q does not name %s", step.Title, name)
			}
			if len(step.Commands) != 0 {
				t.Fatalf("commands = %+v, want none: there is no package to deploy", step.Commands)
			}
		})
	}
}

// A network the data file does not describe falls back to the conversation
// rather than to an empty step.
func TestUnknownNetworkFallsBackToContactUs(t *testing.T) {
	t.Parallel()
	step := edgeStep(t, setupsteps.For(cdn.Provider("someothercdn"), "publisher.example", nil))
	if step.Integration != "contact_us" {
		t.Fatalf("integration = %q, want contact_us", step.Integration)
	}
}

// A publisher reads commands they can run, not commands they have to edit.
func TestHostIsSubstitutedEverywhere(t *testing.T) {
	t.Parallel()
	for _, provider := range allProviders {
		t.Run(string(provider), func(t *testing.T) {
			t.Parallel()
			for _, step := range setupsteps.For(provider, "news.publisher.example", nil) {
				assertNoPlaceholder(t, step.Title)
				assertNoPlaceholder(t, step.Summary)
				assertNoPlaceholder(t, step.Note)
				if part := step.ZoneSecurity; part != nil {
					assertNoPlaceholder(t, part.Title)
					assertNoPlaceholder(t, part.Summary)
				}
				for _, c := range allCommands(step) {
					assertNoPlaceholder(t, c.Run)
					assertNoPlaceholder(t, c.Expect)
				}
			}
		})
	}
}

// At least one command has to actually carry the host, or the substitution is
// passing because there was nothing to substitute.
func TestHostReachesTheCommands(t *testing.T) {
	t.Parallel()
	found := false
	for _, step := range setupsteps.For(cdn.ProviderCloudflare, "news.publisher.example", nil) {
		for _, c := range step.Commands {
			if strings.Contains(c.Run, "news.publisher.example") {
				found = true
			}
		}
	}
	if !found {
		t.Fatal("no command names the publisher's host")
	}
}

// The manifest is attached to the step that asks the publisher to serve it, and
// to no other.
func TestManifestRidesOnTheManifestStep(t *testing.T) {
	t.Parallel()
	manifest := json.RawMessage(`{"ver":"1.0","role":"ROLE_PUBLISHER"}`)
	for _, step := range setupsteps.For(cdn.ProviderCloudflare, "publisher.example", manifest) {
		switch step.ID {
		case "manifest":
			if string(step.Manifest) != string(manifest) {
				t.Fatalf("manifest = %s, want the document that was passed in", step.Manifest)
			}
		default:
			if step.Manifest != nil {
				t.Fatalf("step %q carries a manifest it should not: %s", step.ID, step.Manifest)
			}
		}
	}
}

// A preview that could not build a manifest still shows the path; the step just
// has no document attached.
func TestStepsWithoutAManifest(t *testing.T) {
	t.Parallel()
	for _, step := range setupsteps.For(cdn.ProviderCloudflare, "publisher.example", nil) {
		if step.Manifest != nil {
			t.Fatalf("step %q carries a manifest: %s", step.ID, step.Manifest)
		}
	}
}

// An empty host leaves the text alone rather than producing commands addressed
// to nothing. Substituting an empty string would strip the placeholder and
// leave `curl https:///.well-known/fora.json`, which reads as a command a
// publisher can run and is not one — so the placeholder surviving is the
// property, not the step count.
func TestEmptyHostLeavesTheTextIntact(t *testing.T) {
	t.Parallel()
	got := setupsteps.For(cdn.ProviderCloudflare, "", nil)
	if whole := len(setupsteps.For(cdn.ProviderCloudflare, "publisher.example", nil)); len(got) != whole {
		t.Fatalf("steps = %d, want the whole path of %d", len(got), whole)
	}
	found := false
	for _, step := range got {
		for _, c := range step.Commands {
			if strings.Contains(c.Run, "<host>") {
				found = true
			}
		}
	}
	if !found {
		t.Fatal("no command still carries the placeholder; an empty host was substituted in")
	}
	part := edgeStep(t, got).ZoneSecurity
	if part == nil || len(part.Commands) == 0 || !strings.Contains(part.Commands[len(part.Commands)-1].Run, "<host>") {
		t.Fatal("the zone-security check lost its placeholder; an empty host was substituted into the part")
	}
}

func edgeStep(t *testing.T, path []setupsteps.Step) setupsteps.Step {
	t.Helper()
	for _, step := range path {
		if step.ID == "edge" {
			return step
		}
	}
	t.Fatal("the path has no edge step")
	return setupsteps.Step{}
}

func assertNoPlaceholder(t *testing.T, text string) {
	t.Helper()
	if strings.Contains(text, "<host>") {
		t.Fatalf("a placeholder survived into the text shown to a publisher: %q", text)
	}
}

// allCommands is every command a step shows: its own, then its zone-security
// part's. It is a new slice, so a test never writes into the shared data.
func allCommands(step setupsteps.Step) []setupsteps.Command {
	if step.ZoneSecurity == nil {
		return step.Commands
	}
	return slices.Concat(step.Commands, step.ZoneSecurity.Commands)
}

// A command naming one of the files the console hands over has to name one
// that exists.
//
// This replaces a guard on a step that used to tell publishers to run a build
// script from this repository, which is work they no longer do: the packages
// are built once per release and handed over ready. What the instructions name
// now is those downloads, and the way they go wrong is the same way the script
// argument did -- a rename on one side, an instruction on the other still
// naming what used to be there, and a publisher following a step that points
// at nothing.
//
// The names are written out here: the setup package produces the files, and
// Go's internal rule keeps this package from importing it. So this catches an
// instruction renamed away from a download, not a download renamed away from
// its instruction.
func TestCommandsNameFilesTheConsoleHandsOver(t *testing.T) {
	t.Parallel()
	handedOver := map[string]bool{
		"fora.json":            true,
		"edge-config.json":     true,
		"sample-feed.jsonl":    true,
		"fora-worker.mjs":      true,
		"fora-cloudflare.zip":  true,
		"fora-lambda-edge.zip": true,
	}
	named := 0
	for _, provider := range allProviders {
		for _, step := range setupsteps.For(provider, "publisher.example", nil) {
			for _, c := range allCommands(step) {
				for _, word := range fileNames(c.Run + " " + c.Expect) {
					named++
					if !handedOver[word] {
						t.Fatalf("step %q names %q, which the console does not hand over; "+
							"either the file was renamed or the instruction was not",
							step.ID, word)
					}
				}
			}
		}
	}
	if named == 0 {
		t.Fatal("no instruction names a file the console hands over, so this proved nothing")
	}
}

// fileNames picks out the words that look like one of our artifacts: a bare
// name ending in an extension we produce. It deliberately ignores paths and
// URLs, which are the publisher's own.
func fileNames(text string) []string {
	var out []string
	for _, field := range strings.FieldsFunc(text, func(r rune) bool {
		return r == ' ' || r == '\n' || r == '\t' || r == '"' || r == '\''
	}) {
		field = strings.TrimPrefix(field, "fileb://")
		// Trailing punctuation first. Skipping any word with a colon was meant
		// to ignore URLs, and it also ignored every name that ended a clause --
		// which is where the one wrong name in these instructions sat.
		field = strings.TrimRight(field, ".,;:)")
		if strings.Contains(field, "/") || strings.Contains(field, "://") {
			continue
		}
		if strings.HasSuffix(field, ".json") || strings.HasSuffix(field, ".mjs") ||
			strings.HasSuffix(field, ".zip") || strings.HasSuffix(field, ".jsonl") {
			out = append(out, field)
		}
	}
	return out
}

// RunnableByHand drops the commands a caller answers by asking the site, and
// keeps everything that needs a person. The step itself survives either way:
// its title, summary and note describe work that happened, and a note is where
// an integration says its written procedure is not finished yet. The
// zone-security part survives whole, because all of it is work a person does.
func TestRunnableByHandKeepsOnlyTheWorkAPersonDoes(t *testing.T) {
	t.Parallel()
	for _, provider := range allProviders {
		t.Run(string(provider), func(t *testing.T) {
			t.Parallel()
			full := setupsteps.For(provider, "publisher.example", nil)
			trimmed := setupsteps.RunnableByHand(full)
			if len(trimmed) != len(full) {
				t.Fatalf("steps = %d after trimming, want %d", len(trimmed), len(full))
			}
			for i, step := range trimmed {
				if step.Title != full[i].Title || step.Summary != full[i].Summary ||
					step.Note != full[i].Note || !reflect.DeepEqual(step.ZoneSecurity, full[i].ZoneSecurity) {
					t.Fatalf("step %q lost its text: %+v", step.ID, step)
				}
				for _, c := range step.Commands {
					if c.Checked {
						t.Fatalf("step %q kept a command the caller answers: %q",
							step.ID, c.Label)
					}
				}
			}
		})
	}
}

// Every command marked as answerable from outside is a request to a public
// address. That is what makes it answerable: a caller with no access to the
// publisher's CDN account can still make it.
//
// The guard is the point. Marking "terraform apply" or "fastly compute publish"
// would make the console drop a deployment step from the instructions and
// report nothing in its place, leaving a publisher with no way to learn the
// work exists.
func TestOnlyPublicRequestsAreMarkedAnswerable(t *testing.T) {
	t.Parallel()
	marked := 0
	for _, provider := range allProviders {
		for _, step := range setupsteps.For(provider, "publisher.example", nil) {
			for _, c := range step.Commands {
				if !c.Checked {
					continue
				}
				marked++
				if !strings.HasPrefix(strings.TrimSpace(c.Run), "curl ") {
					t.Fatalf("step %q marks %q answerable, but it runs %q",
						step.ID, c.Label, c.Run)
				}
			}
		}
	}
	if marked == 0 {
		t.Fatal("no command is marked answerable, so the console has nothing to take over")
	}
}

// A publisher who has never used wrangler has not authorised it for their
// Cloudflare account. The commands the console shows on Cloudflare log in
// first, in the same block as the deploy, so the authorisation is a step they
// can read rather than a browser window they did not expect, and the block
// says which Node.js wrangler needs, because wrangler declares one.
func TestCloudflareDeployLogsInFirst(t *testing.T) {
	t.Parallel()
	step := edgeStep(t, setupsteps.RunnableByHand(setupsteps.For(cdn.ProviderCloudflare, "publisher.example", nil)))
	for _, c := range step.Commands {
		login, deploy := strings.Index(c.Run, "npx wrangler login"), strings.Index(c.Run, "npx wrangler deploy")
		if deploy < 0 {
			continue
		}
		if login < 0 || login > deploy {
			t.Fatalf("%q runs %q; want npx wrangler login before npx wrangler deploy", c.Label, c.Run)
		}
		if !strings.Contains(c.Expect, "Node.js") {
			t.Fatalf("%q does not say which Node.js wrangler needs: %q", c.Label, c.Expect)
		}
		return
	}
	t.Fatalf("the Cloudflare steps a publisher runs have no npx wrangler deploy: %+v", step.Commands)
}

// TestStepTextIsPlainText: the wizard draws this text with x-text and the
// public preview returns it as it is, so both show it as plain text. Markdown
// in it would reach them as source: bold marks, a link's brackets, an
// autolink's angle brackets, a code span's backticks. The README inside each
// package adds its own formatting and links in its own template instead. A
// command's run line is exempt: it is shown as a command, never as prose. The
// zone-security part is drawn and returned the same way, so its text is held
// to the same rule.
func TestStepTextIsPlainText(t *testing.T) {
	t.Parallel()
	for _, provider := range allProviders {
		for _, step := range setupsteps.For(provider, "publisher.example", nil) {
			texts := []string{step.Title, step.Summary, step.Note}
			if part := step.ZoneSecurity; part != nil {
				texts = append(texts, part.Title, part.Summary)
			}
			for _, c := range allCommands(step) {
				texts = append(texts, c.Label, c.Expect)
			}
			for _, text := range texts {
				for _, mark := range []string{"**", "](", "<http", "`"} {
					if strings.Contains(text, mark) {
						t.Fatalf("%s, step %s: %q carries %q, which the wizard and the preview show as it is",
							provider, step.ID, text, mark)
					}
				}
			}
		}
	}
}
