// Structural guard: one set of zone-security rules.
//
// The console hands a publisher who keeps their CDN's bot protection on a rule
// that lets signed requests through it, and the edge's deployment
// instructions give the same publisher the same rule. The setup steps are
// compiled in and the instructions are a document, so nothing else compares
// them, and a rule changed in one place only leaves the other one wrong. This
// guard reads section 7 of src/edge/DEPLOYMENT.md. For every network the
// console sets up (cdn.SelfServe), it requires what each command of the
// network's zone-security part has the publisher paste or run, word for word,
// in the form the instructions write it, with <host> left in. The labels and
// the answers to expect are written for each reader in its own words, so they
// are not compared.
package guards

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/cdn"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/setupsteps"
)

func TestZoneSecurityRulesAreTheDeploymentInstructions(t *testing.T) {
	t.Parallel()
	doc, err := os.ReadFile(filepath.Join(repoRoot(t), "src", "edge", "DEPLOYMENT.md"))
	if err != nil {
		t.Fatal(err)
	}
	section := deploymentSection(t, string(doc), "7")
	networks := cdn.SelfServe()
	if len(networks) == 0 {
		t.Fatal("the console sets up no network, so there is nothing to hold the instructions to")
	}
	for _, network := range networks {
		part := setupsteps.EdgeStep(network, "").ZoneSecurity
		if part == nil || len(part.Commands) == 0 {
			t.Fatalf("%s carries no zone-security part, so there is nothing to hold the instructions to", network)
		}
		for _, c := range part.Commands {
			if !strings.Contains(section, c.Run) {
				t.Fatalf("section 7 of DEPLOYMENT.md does not carry %s's %q word for word:\n%s",
					network, c.Label, c.Run)
			}
		}
	}
}

// deploymentSection is the text of one numbered section of a deployment
// document, from its "## <number>." heading to the next "## " heading. A
// missing heading fails the test, so a document whose sections were renumbered
// cannot pass by holding nothing.
func deploymentSection(t *testing.T, doc, number string) string {
	t.Helper()
	heading := "\n## " + number + ". "
	start := strings.Index(doc, heading)
	if start < 0 {
		t.Fatalf("the document has no section %s", number)
	}
	rest := doc[start+len(heading):]
	if end := strings.Index(rest, "\n## "); end >= 0 {
		rest = rest[:end]
	}
	return rest
}
