package ci

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const validAction = `name: careenage
inputs:
  command:
    required: true
  config:
    required: true
  name:
    required: true
  bed: {}
  state_dir: {}
  evidence: {}
  args: {}
  binary: {}
runs:
  using: composite
  steps:
    - id: adapter
      shell: sh
      run: 'ci/adapter.sh ${{ inputs.command }}'
`

const validComponent = `spec:
  inputs:
    stage:
      default: test
    command: {}
    config: {}
    name: {}
    bed:
      default: ""
    state_dir:
      default: ""
    evidence:
      default: ""
    args:
      default: ""
    binary:
      default: ""
---

"careenage:$[[ inputs.name ]]":
  stage: $[[ inputs.stage ]]
  script:
    - ci/adapter.sh $[[ inputs.command ]]
`

func writeFixtures(t *testing.T, action, component string) string {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "templates"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ActionPath), []byte(action), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ComponentPath), []byte(component), 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}

// The adapters that actually ship must conform. This is the check that would
// catch a real adapter drifting, not just a fixture.
func TestConformRealAdapters(t *testing.T) {
	findings, err := Conform(filepath.Join("..", ".."))
	if err != nil {
		t.Fatalf("Conform: %v", err)
	}
	if len(findings) != 0 {
		for _, f := range findings {
			t.Errorf("unexpected finding: %s", f)
		}
	}
}

func TestConformAcceptsAThinPair(t *testing.T) {
	root := writeFixtures(t, validAction, validComponent)
	findings, err := Conform(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(findings) != 0 {
		t.Fatalf("a thin pair must conform, got %v", findings)
	}
}

// Every negative control below is one way an adapter could stop being a thin
// wrapper. Each must produce a finding.

func TestConformRefusesASecondStep(t *testing.T) {
	action := strings.Replace(validAction,
		"    - id: adapter\n      shell: sh\n      run: 'ci/adapter.sh ${{ inputs.command }}'\n",
		"    - id: adapter\n      shell: sh\n      run: 'ci/adapter.sh ${{ inputs.command }}'\n"+
			"    - id: extra\n      shell: sh\n      run: 'echo done'\n", 1)
	findings, err := Conform(writeFixtures(t, action, validComponent))
	if err != nil {
		t.Fatal(err)
	}
	if !hasFinding(findings, "steps") {
		t.Fatalf("a second step must be a finding, got %v", findings)
	}
}

func TestConformRefusesCallingTheCLIDirectly(t *testing.T) {
	action := strings.Replace(validAction, "ci/adapter.sh ${{ inputs.command }}",
		"./careenage ${{ inputs.command }}", 1)
	findings, err := Conform(writeFixtures(t, action, validComponent))
	if err != nil {
		t.Fatal(err)
	}
	if !hasFinding(findings, "does not invoke "+Entrypoint) {
		t.Fatalf("an adapter that bypasses the shared body must be a finding, got %v", findings)
	}
}

func TestConformRefusesInlineLogic(t *testing.T) {
	action := strings.Replace(validAction, "ci/adapter.sh ${{ inputs.command }}",
		"ci/adapter.sh ${{ inputs.command }} || true", 1)
	findings, err := Conform(writeFixtures(t, action, validComponent))
	if err != nil {
		t.Fatal(err)
	}
	if !hasFinding(findings, "logic of its own") {
		t.Fatalf("inline logic must be a finding, got %v", findings)
	}
}

func TestConformRefusesAMissingSharedInput(t *testing.T) {
	component := strings.Replace(validComponent, "    binary:\n      default: \"\"\n", "", 1)
	findings, err := Conform(writeFixtures(t, validAction, component))
	if err != nil {
		t.Fatal(err)
	}
	if !hasFinding(findings, "binary") {
		t.Fatalf("a missing shared input must be a finding, got %v", findings)
	}
}

func TestConformRefusesBeforeScript(t *testing.T) {
	component := strings.Replace(validComponent, `    - ci/adapter.sh $[[ inputs.command ]]`,
		"    - ci/adapter.sh $[[ inputs.command ]]\n  before_script:\n    - echo setup", 1)
	findings, err := Conform(writeFixtures(t, validAction, component))
	if err != nil {
		t.Fatal(err)
	}
	if !hasFinding(findings, "before_script") {
		t.Fatalf("before_script must be a finding, got %v", findings)
	}
}

func TestConformErrorsOnAMalformedAdapter(t *testing.T) {
	// An action with no inputs cannot be checked, so it is an error rather than
	// a silent pass.
	root := writeFixtures(t, "name: careenage\nruns:\n  using: composite\n", validComponent)
	if _, err := Conform(root); err == nil {
		t.Fatal("an action with no inputs must be an error")
	}
	// A component that defines two jobs cannot be a thin wrapper of one command.
	twoJobs := validComponent + `
"careenage:second":
  script:
    - ci/adapter.sh verify
`
	root = writeFixtures(t, validAction, twoJobs)
	if _, err := Conform(root); err == nil {
		t.Fatal("a component with two jobs must be an error")
	}
}

func hasFinding(findings []Finding, substr string) bool {
	for _, f := range findings {
		if strings.Contains(f.Problem, substr) {
			return true
		}
	}
	return false
}
