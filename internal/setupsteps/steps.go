// Package setupsteps carries the onboarding path a publisher is shown: what they
// do, in what order, and the commands for the network they already run.
//
// The text lives in a data file next to this code rather than on the public
// website, so the website has nothing to keep in step, and every reader reads
// one copy of it. The public preview answers a visitor with the whole path, in
// the publisher console's own order: the business, the domain, the terms, and
// the two tasks that connect the site, the discovery file and the edge
// package. The console reads only the network's edge step, with the
// publisher's real values in it, twice: for the deploy commands on the
// wizard's last step, and for the README inside each package it hands over.
package setupsteps

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/cdn"
)

//go:embed steps.json
var stepsJSON []byte

// hostPlaceholder is replaced with the publisher's own host wherever it appears
// in the data file, so a publisher reads commands they can run rather than
// commands they have to edit first.
const hostPlaceholder = "<host>"

// Command is one thing to run, and what it should answer.
//
// Checked marks a command the console answers on the publisher's behalf. Every
// such command is a curl against a public address, and the checked commands of
// a network's edge step are exactly the questions the console's last step asks
// the site, in its order -- a console test holds the two lists equal. The
// console asks every site the same questions, so the data file writes them
// once, as the package checks every package variant ends with. A curl the
// console does not ask has no place among a step's commands: marked, it fails
// that test, and unmarked, the wizard would show it as work to do, which a
// console test refuses. The one such curl, the zone-security check, sits in
// the step's ZoneSecurity part, whose commands are never marked. The
// deployment commands are not marked: they run against the publisher's own
// CDN account with the publisher's own credentials, which is exactly what we
// do not hold.
//
// Run is empty for a step done by hand in a web console, which has nothing to
// paste: its instruction is Expect alone, and no code block is drawn for it.
// A long shell command is split with " \" continuations so it fits its block
// without scrolling sideways. A rule pasted into a CDN's own editor is written
// the way that editor takes it: Cloudflare's expression on one line, and AWS
// WAF's statement as indented JSON.
type Command struct {
	Label  string `json:"label"`
	Run    string `json:"run,omitempty"`
	Expect string `json:"expect,omitempty"`
	// Checked says the answer can be obtained by asking the site. See the type
	// comment; RunnableByHand drops these.
	Checked bool `json:"checked,omitempty"`
}

// ZoneSecurity is the part of a package network's edge step for a publisher
// who keeps the network's own bot protection on in front of the package. It
// holds the rule or rules that let signed requests and the two discovery
// documents through that protection, with where each goes, and then one
// request that shows them working.
//
// It is a fallback. While the bot protection refuses AI agents without a
// signature, the console's package check, which asks as one, cannot see the
// package. So the summary tells the publisher to let those agents through
// until the domain is verified, and to add the rule after that.
//
// None of its commands is checked: its check carries a sig parameter, and the
// console never sends one. ByHand and Checks never return them, because they
// read the step's own commands only.
type ZoneSecurity struct {
	Title   string `json:"title"`
	Summary string `json:"summary"`
	// Commands are the rule or rules first, then the one check.
	Commands []Command `json:"commands"`
}

// Step is one stage of onboarding.
type Step struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	Summary string `json:"summary"`
	// Integration names the path this step takes for the detected network. It
	// is set on the edge step only, and is "contact_us" when no supported
	// network was found.
	Integration string `json:"integration,omitempty"`
	// Commands are what the publisher runs, when the step has commands.
	Commands []Command `json:"commands,omitempty"`
	// ZoneSecurity is set on the edge step of a network that hands over a
	// package, and is nil on every other step.
	ZoneSecurity *ZoneSecurity `json:"zone_security,omitempty"`
	// Manifest is the discovery document this publisher would serve, carried
	// on the step that asks them to serve it.
	Manifest json.RawMessage `json:"manifest,omitempty"`
	// Note is a caveat about this step, such as an integration whose written
	// procedure does not exist yet.
	Note string `json:"note,omitempty"`
}

// data is the parsed file: the steps that are the same for everyone, the
// per-network variant of the edge step, and the checks every variant that
// hands over a package ends with.
type data struct {
	Steps []Step `json:"steps"`
	// PackageChecks are written once because they are the same for every
	// network; withPackageChecks adds them to each package variant.
	PackageChecks []Command       `json:"package_checks"`
	Integrations  map[string]Step `json:"integrations"`
}

// parsed is decoded once. A malformed data file is a build-time mistake that
// would otherwise surface as an empty step list on a live request, so it panics
// here instead: the file is compiled in, so if it parses at startup it parses
// for every request.
var parsed = mustParse()

func mustParse() data {
	var d data
	if err := json.Unmarshal(stepsJSON, &d); err != nil {
		panic(fmt.Sprintf("steps: the embedded step data does not parse: %v", err))
	}
	return withPackageChecks(d)
}

// withPackageChecks ends every variant that hands over a package with the
// package checks, after the variant's own commands, so the checks come after
// the deployment they check wherever the whole step is shown. A conversation
// has nothing to check and gets none.
func withPackageChecks(d data) data {
	for name, step := range d.Integrations {
		if step.Integration == IntegrationEdgePackage {
			step.Commands = slices.Concat(step.Commands, d.PackageChecks)
			d.Integrations[name] = step
		}
	}
	return d
}

// For returns the onboarding path for one publisher: the shared steps in order,
// with the edge step replaced by the variant for the network they run and the
// manifest attached to the step that asks them to serve it.
//
// A publisher on no supported network gets the same path with a different edge
// step, rather than a truncated one. The other steps are the same work
// whichever network they use, and showing them is what makes the conversation
// they are invited into a short one.
func For(provider cdn.Provider, host string, manifest json.RawMessage) []Step {
	out := make([]Step, 0, len(parsed.Steps))
	for _, step := range parsed.Steps {
		if step.ID == edgeStepID {
			out = append(out, EdgeStep(provider, host))
			continue
		}
		if step.ID == manifestStepID {
			step.Manifest = manifest
		}
		out = append(out, substituteHost(step, host))
	}
	return out
}

// EdgeStep is the edge step for one network, with the publisher's host in it:
// how to deploy the package, and how to check it once it is deployed.
//
// It is the step For puts in the path, so a caller that needs only this step
// reads exactly what the whole path shows. A network the data file does not
// describe gets the contact-us variant, as it does in the path.
func EdgeStep(provider cdn.Provider, host string) Step {
	return substituteHost(integrationStep(provider), host)
}

// ByHand is the step's commands a person runs, in the data file's order: the
// ones that need the publisher's own CDN account. Nil when there are none.
func (s Step) ByHand() []Command { return s.commandsWhere(false) }

// Checks is the step's checked commands, in the data file's order: the requests
// to public addresses that show whether the step worked. Nil when there are
// none.
//
// ByHand and Checks are two methods rather than one function with two results,
// so a caller cannot take one list for the other.
func (s Step) Checks() []Command { return s.commandsWhere(true) }

// commandsWhere is the step's commands whose Checked flag equals checked.
func (s Step) commandsWhere(checked bool) []Command {
	var out []Command
	for _, c := range s.Commands {
		if c.Checked == checked {
			out = append(out, c)
		}
	}
	return out
}

// RunnableByHand drops the commands a caller has already answered by asking
// the site, leaving the steps that still need a person.
//
// It exists so one data file serves every reader. The public preview page
// shows a visitor the whole procedure, checks included, because it has no site
// of theirs to ask and nothing to report, and the README inside each package
// keeps the checks for the same reason: it is read without the console. The
// wizard has both, so showing a publisher a command whose answer is printed
// further up the same page asks them to do work to learn what they have just
// been told.
//
// A step whose commands were all checked keeps its title, summary and note: the
// step still happened, and the note is where an integration says its written
// procedure is not finished. The zone-security part is kept whole: none of its
// commands is checked, and the request it ends with is one the console never
// makes.
func RunnableByHand(steps []Step) []Step {
	out := make([]Step, 0, len(steps))
	for _, step := range steps {
		step.Commands = step.ByHand()
		out = append(out, step)
	}
	return out
}

// The two steps For has to recognise: the one whose content depends on the
// network, and the one that carries the manifest.
const (
	edgeStepID     = "edge"
	manifestStepID = "manifest"
)

// The two paths an edge step can take, as the data file writes them.
const (
	// IntegrationEdgePackage means a package is shipped for the network and
	// the step says how to deploy it. Such a variant ends with the package
	// checks and carries a zone-security part.
	IntegrationEdgePackage = "edge_package"
	// IntegrationContactUs means no package is shipped and the step is a
	// conversation.
	IntegrationContactUs = "contact_us"
)

// Integration names the path the edge step of a route takes. The preview
// copies it into the answer's cdn.integration rather than deciding again, so
// the answer's two fields cannot disagree.
func Integration(path []Step) string {
	for _, step := range path {
		if step.ID == edgeStepID {
			return step.Integration
		}
	}
	return ""
}

// integrationStep picks the variant for a network, falling back to the
// contact-us path for anything the data file does not describe.
func integrationStep(provider cdn.Provider) Step {
	if step, ok := parsed.Integrations[string(provider)]; ok {
		return step
	}
	return parsed.Integrations[string(cdn.ProviderNone)]
}

// substituteHost puts the publisher's own host into the text.
//
// The parsed data is shared by every request, so nothing here writes into it.
// With a host, the commands come back in new slices and the zone-security part
// is a copy: writing into the shared part would show the first publisher's host
// to every publisher after them. With no host, the step comes back as the data
// holds it, sharing its commands and its part, so a caller must not write into
// it.
func substituteHost(step Step, host string) Step {
	if host == "" {
		return step
	}
	step.Title = withHost(step.Title, host)
	step.Summary = withHost(step.Summary, host)
	step.Note = withHost(step.Note, host)
	step.Commands = commandsWithHost(step.Commands, host)
	if step.ZoneSecurity != nil {
		part := *step.ZoneSecurity
		part.Title = withHost(part.Title, host)
		part.Summary = withHost(part.Summary, host)
		part.Commands = commandsWithHost(part.Commands, host)
		step.ZoneSecurity = &part
	}
	return step
}

// withHost puts the publisher's own host where the text holds the placeholder.
func withHost(text, host string) string {
	return strings.ReplaceAll(text, hostPlaceholder, host)
}

// commandsWithHost is the commands with the publisher's host in what they run
// and in what they say to expect, in a new slice. Each command is copied whole
// before those two fields change, so a field added to Command later is carried
// along rather than dropped.
func commandsWithHost(commands []Command, host string) []Command {
	if len(commands) == 0 {
		return commands
	}
	out := make([]Command, len(commands))
	for i, c := range commands {
		c.Run = withHost(c.Run, host)
		c.Expect = withHost(c.Expect, host)
		out[i] = c
	}
	return out
}
