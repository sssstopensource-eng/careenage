package policy

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// chainsawForbiddenSteps names the Chainsaw step operations the shipped suites
// may not use.
//
// The reason is scope, not taste. Every kubectl and helm call careenage makes
// goes through the guard, which owns the target and the verb allowlist. A
// Chainsaw step does not. `careenage policy verify` reaches the chainsaw BINARY
// through the one guarded exec path, but the steps chainsaw then runs are its
// own: an apply or a delete inside the suite never passes the ownership check or
// the verb allowlist. So a suite may assert and apply - the operations that keep
// it inside the guarantee the registry claims - and it may not delete, exec into
// a workload, or run an arbitrary command or script, each of which is exactly
// the escape the guarded path exists to close.
var chainsawForbiddenSteps = map[string]bool{
	"delete":  true,
	"exec":    true,
	"command": true,
	"script":  true,
}

// ChainsawFinding is one step that would run outside the guarded path.
type ChainsawFinding struct {
	// File is the suite the step was found in.
	File string
	// Step is the step's declared name, empty when it has none.
	Step string
	// Op is the operation that escapes the guard.
	Op string
}

// String renders a finding for a log line.
func (f ChainsawFinding) String() string {
	step := f.Step
	if step == "" {
		step = "(unnamed)"
	}
	return fmt.Sprintf("%s: step %q uses %q, which runs outside the guarded path", f.File, step, f.Op)
}

// CheckChainsawSuites reads every Chainsaw suite under dir and reports the step
// operations that run outside the guarded path.
//
// It is the enforcement behind the guard-refuses-delete claim: that claim is
// about the GUARDED path, and the shipped suites are held to the same standard
// here, so the guarantee cannot quietly become false the day someone adds a
// delete step to a proof.
func CheckChainsawSuites(dir string) ([]ChainsawFinding, error) {
	var out []ChainsawFinding
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		switch strings.ToLower(filepath.Ext(path)) {
		case ".yaml", ".yml":
		default:
			return nil
		}
		findings, err := checkChainsawFile(path)
		if err != nil {
			return err
		}
		out = append(out, findings...)
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].File != out[j].File {
			return out[i].File < out[j].File
		}
		if out[i].Step != out[j].Step {
			return out[i].Step < out[j].Step
		}
		return out[i].Op < out[j].Op
	})
	return out, nil
}

// checkChainsawFile inspects one suite. A Chainsaw Test puts its operations in
// spec.steps[].try/catch/finally sequences; each element of such a sequence is a
// step whose keys are the operation (plus an optional timeout).
func checkChainsawFile(path string) ([]ChainsawFinding, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var root yaml.Node
	if err := yaml.Unmarshal(raw, &root); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	var out []ChainsawFinding
	for _, step := range stepsOf(&root) {
		name := scalar(mapValue(step, "name"))
		for _, block := range []string{"try", "catch", "finally"} {
			for _, op := range stepOps(step, block) {
				if chainsawForbiddenSteps[op] {
					out = append(out, ChainsawFinding{File: path, Step: name, Op: op})
				}
			}
		}
	}
	return out, nil
}

// stepsOf returns the elements of spec.steps, or nil when the document is not a
// Chainsaw Test.
func stepsOf(root *yaml.Node) []*yaml.Node {
	doc := root
	if doc.Kind == yaml.DocumentNode && len(doc.Content) > 0 {
		doc = doc.Content[0]
	}
	steps := mapValue(mapValue(doc, "spec"), "steps")
	if steps == nil || steps.Kind != yaml.SequenceNode {
		return nil
	}
	return steps.Content
}

// stepOps returns the operation keys of one try/catch/finally block.
func stepOps(step *yaml.Node, block string) []string {
	seq := mapValue(step, block)
	if seq == nil || seq.Kind != yaml.SequenceNode {
		return nil
	}
	var ops []string
	for _, el := range seq.Content {
		if el.Kind != yaml.MappingNode {
			continue
		}
		for i := 0; i+1 < len(el.Content); i += 2 {
			op := el.Content[i].Value
			// timeout may sit alongside the operation, so it is not an
			// operation itself.
			if op == "timeout" {
				continue
			}
			ops = append(ops, op)
		}
	}
	return ops
}

// mapValue returns the value of a mapping node's key, or nil.
func mapValue(n *yaml.Node, key string) *yaml.Node {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return n.Content[i+1]
		}
	}
	return nil
}

// scalar returns a node's scalar value, or "".
func scalar(n *yaml.Node) string {
	if n == nil {
		return ""
	}
	return n.Value
}
