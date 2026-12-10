package setupsteps

import (
	"bytes"
	"encoding/json"
	"testing"
)

// TestTheChecksAreWrittenOnlyAsPackageChecks reads the data file as it is
// written, before the package checks are added to any variant.
//
// The checks are the questions the console asks every site, so they live once,
// under package_checks, and every one of them is marked checked. A variant that
// writes a checked command of its own adds a question to its network alone. If
// every package variant wrote the same one, each network would still hand over
// the same checks, so only the file as written shows it.
func TestTheChecksAreWrittenOnlyAsPackageChecks(t *testing.T) {
	t.Parallel()
	var d data
	if err := json.Unmarshal(stepsJSON, &d); err != nil {
		t.Fatal(err)
	}
	if len(d.PackageChecks) == 0 {
		t.Fatal("the data file writes no package checks")
	}
	for _, c := range d.PackageChecks {
		if !c.Checked {
			t.Fatalf("the package check %q is not marked checked", c.Label)
		}
	}
	for name, step := range d.Integrations {
		for _, c := range step.Commands {
			if c.Checked {
				t.Fatalf("%s writes the checked command %q of its own; "+
					"the checks belong under package_checks", name, c.Label)
			}
		}
	}
}

// TestTheDataFileHasNoKeyTheCodeDropsSilently reads the data file strictly.
//
// The file is read leniently at start-up, so a key the code has no field for
// disappears without an error: a misspelt key reads as text that is not there,
// and every reader shows the step without it. Reading the file here with
// unknown keys refused turns that silence into a failure.
func TestTheDataFileHasNoKeyTheCodeDropsSilently(t *testing.T) {
	t.Parallel()
	var file struct {
		Comment []string `json:"_comment"`
		data
	}
	strict := json.NewDecoder(bytes.NewReader(stepsJSON))
	strict.DisallowUnknownFields()
	if err := strict.Decode(&file); err != nil {
		t.Fatalf("the data file has a key the code does not read: %v", err)
	}
	if len(file.Comment) == 0 || len(file.Steps) == 0 || len(file.Integrations) == 0 {
		t.Fatal("the strict read found no comment, steps or variants, so it proved nothing")
	}
}
