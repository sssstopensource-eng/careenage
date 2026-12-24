package policy

import (
	"os"
	"path/filepath"
	"testing"
)

// TestShippedChainsawSuitesStayInsideTheGuard pins the narrowed
// guard-refuses-delete claim: the claim is about the guarded path, and the
// suites careenage ships are held to the same standard, so this fails the day a
// proof grows a step that escapes the guard.
func TestShippedChainsawSuitesStayInsideTheGuard(t *testing.T) {
	findings, err := CheckChainsawSuites(filepath.Join("..", "..", "test", "chainsaw"))
	if err != nil {
		t.Fatalf("CheckChainsawSuites: %v", err)
	}
	for _, f := range findings {
		t.Errorf("shipped suite escapes the guard: %s", f)
	}
}

// TestChainsawStepOutsideTheGuardIsRefused is the negative control: a suite that
// deleted, exec'd, or ran a command or script must be reported, in each block a
// step can live in.
func TestChainsawStepOutsideTheGuardIsRefused(t *testing.T) {
	cases := []struct {
		name     string
		step     string
		wantOp   string
		wantStep string
	}{
		{
			name: "delete in try",
			step: `
    - name: remove a thing
      try:
        - delete:
            file: resources/pod.yaml`,
			wantOp:   "delete",
			wantStep: "remove a thing",
		},
		{
			name: "exec in catch",
			step: `
    - name: poke the workload
      try:
        - apply:
            file: resources/pod.yaml
      catch:
        - exec:
            command: echo hi`,
			wantOp:   "exec",
			wantStep: "poke the workload",
		},
		{
			name: "script in finally",
			step: `
    - name: tidy up
      try:
        - assert:
            resource:
              kind: Pod
      finally:
        - script:
            content: kubectl delete pod everything`,
			wantOp:   "script",
			wantStep: "tidy up",
		},
		{
			name: "command in try",
			step: `
    - name: shell out
      try:
        - command:
            entrypoint: rm
            args: ["-rf", "/"]`,
			wantOp:   "command",
			wantStep: "shell out",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			suite := `apiVersion: chainsaw.kyverno.io/v1alpha1
kind: Test
metadata:
  name: fixture
spec:
  steps:` + tc.step + "\n"
			path := filepath.Join(dir, "chainsaw-test.yaml")
			if err := os.WriteFile(path, []byte(suite), 0o644); err != nil {
				t.Fatal(err)
			}
			findings, err := CheckChainsawSuites(dir)
			if err != nil {
				t.Fatalf("CheckChainsawSuites: %v", err)
			}
			if len(findings) != 1 {
				t.Fatalf("want exactly one finding, got %d: %v", len(findings), findings)
			}
			if findings[0].Op != tc.wantOp {
				t.Errorf("op: want %q, got %q", tc.wantOp, findings[0].Op)
			}
			if findings[0].Step != tc.wantStep {
				t.Errorf("step: want %q, got %q", tc.wantStep, findings[0].Step)
			}
		})
	}
}

// TestChainsawStepTimeoutIsNotAnOperation guards the one field that legitimately
// sits beside an operation.
func TestChainsawStepTimeoutIsNotAnOperation(t *testing.T) {
	dir := t.TempDir()
	suite := `apiVersion: chainsaw.kyverno.io/v1alpha1
kind: Test
metadata:
  name: fixture
spec:
  steps:
    - name: a slow apply
      try:
        - apply:
            file: resources/pod.yaml
          timeout: 1m
`
	path := filepath.Join(dir, "chainsaw-test.yaml")
	if err := os.WriteFile(path, []byte(suite), 0o644); err != nil {
		t.Fatal(err)
	}
	findings, err := CheckChainsawSuites(dir)
	if err != nil {
		t.Fatalf("CheckChainsawSuites: %v", err)
	}
	if len(findings) != 0 {
		t.Errorf("a per-step timeout is not an operation, got %v", findings)
	}
}
