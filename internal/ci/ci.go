// Package ci holds the CI adapter contract and the conformance check that keeps
// the adapters from drifting apart.
//
// careenage ships two CI adapters - a reusable GitHub Action and a GitLab CI
// component. They are not two implementations of the same thing: they declare
// the same inputs and both invoke ONE shared body (ci/adapter.sh), which is the
// only place the exit-code contract is enforced. This package states that
// contract and checks it against the real files, so an adapter that grew logic
// of its own, dropped an input, or stopped delegating is a failure rather than a
// quiet divergence.
package ci

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// Entrypoint is the one script both adapters must invoke. The adapters map the
// platform's inputs to the environment it reads; they run no CLI command
// themselves.
const Entrypoint = "ci/adapter.sh"

// Paths of the two adapters, relative to the repo root.
const (
	ActionPath    = "action.yml"
	ComponentPath = "templates/careenage.yml"
)

// SharedInputs are the inputs BOTH adapters must declare under the same names,
// so a careenage command configured for one platform means the same command on
// the other. A platform may add its own (a GitLab stage, say); the shared set is
// the contract.
var SharedInputs = []string{"args", "bed", "binary", "command", "config", "evidence", "name", "state_dir"}

// Finding is one conformance problem.
type Finding struct {
	Adapter string
	Problem string
}

func (f Finding) String() string { return f.Adapter + ": " + f.Problem }

// Conform checks the adapters under root against the contract and returns every
// way they violate it. An empty result means the two adapters delegate to the
// same body, declare the same inputs, and carry no logic of their own.
func Conform(root string) ([]Finding, error) {
	var out []Finding
	add := func(adapter, problem string) { out = append(out, Finding{Adapter: adapter, Problem: problem}) }

	action, err := loadAction(filepath.Join(root, ActionPath))
	if err != nil {
		return nil, err
	}
	component, job, err := loadComponent(filepath.Join(root, ComponentPath))
	if err != nil {
		return nil, err
	}

	// The GitHub Action: composite, ONE step, and that step invokes the shared
	// body and nothing else.
	if action.Runs.Using != "composite" {
		add(ActionPath, fmt.Sprintf("runs.using is %q, want composite", action.Runs.Using))
	}
	if len(action.Runs.Steps) != 1 {
		add(ActionPath, fmt.Sprintf("has %d steps; a thin adapter has exactly one", len(action.Runs.Steps)))
	}
	for i, s := range action.Runs.Steps {
		if !strings.Contains(s.Run, Entrypoint) {
			add(ActionPath, fmt.Sprintf("step %d does not invoke %s", i, Entrypoint))
		}
		if reason := hasLogic(s.Run); reason != "" {
			add(ActionPath, fmt.Sprintf("step %d carries logic of its own (%s)", i, reason))
		}
	}

	// The GitLab component: ONE script entry, invoking the shared body, and no
	// before_script/after_script around it.
	if len(job.Script) != 1 {
		add(ComponentPath, fmt.Sprintf("has %d script entries; a thin adapter has exactly one", len(job.Script)))
	}
	for i, s := range job.Script {
		if !strings.Contains(s, Entrypoint) {
			add(ComponentPath, fmt.Sprintf("script entry %d does not invoke %s", i, Entrypoint))
		}
		if reason := hasLogic(s); reason != "" {
			add(ComponentPath, fmt.Sprintf("script entry %d carries logic of its own (%s)", i, reason))
		}
	}
	if job.BeforeScript != nil || job.AfterScript != nil {
		add(ComponentPath, "declares before_script/after_script; a thin adapter has neither")
	}

	// Both must declare the shared inputs, under the same names.
	for _, adapter := range []struct {
		path   string
		inputs map[string]input
	}{{ActionPath, action.Inputs}, {ComponentPath, component.Spec.Inputs}} {
		var missing []string
		for _, want := range SharedInputs {
			if _, ok := adapter.inputs[want]; !ok {
				missing = append(missing, want)
			}
		}
		if len(missing) > 0 {
			sort.Strings(missing)
			add(adapter.path, "does not declare the shared input(s) "+strings.Join(missing, ", "))
		}
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].Adapter != out[j].Adapter {
			return out[i].Adapter < out[j].Adapter
		}
		return out[i].Problem < out[j].Problem
	})
	return out, nil
}

// hasLogic reports why a script line is more than a single command invocation, or
// "" when it is one. It is a deliberately crude check: the point is to catch an
// adapter that grew a conditional, a fallback or a second command, not to parse
// shell.
func hasLogic(line string) string {
	trimmed := strings.TrimSpace(line)
	if strings.Contains(trimmed, "\n") {
		return "more than one line"
	}
	for _, token := range []string{"&&", "||", ";"} {
		if strings.Contains(trimmed, token) {
			return token
		}
	}
	return ""
}

// input is one declared adapter input, held loosely: the check cares that the
// shared names are declared, not about each platform's description text.
type input struct {
	Description string  `yaml:"description"`
	Default     *string `yaml:"default"`
	Required    bool    `yaml:"required"`
}

type actionFile struct {
	Inputs map[string]input `yaml:"inputs"`
	Runs   struct {
		Using string `yaml:"using"`
		Steps []struct {
			ID    string `yaml:"id"`
			Shell string `yaml:"shell"`
			Run   string `yaml:"run"`
		} `yaml:"steps"`
	} `yaml:"runs"`
}

type componentFile struct {
	Spec struct {
		Inputs map[string]input `yaml:"inputs"`
	} `yaml:"spec"`
}

type componentJob struct {
	Script       []string `yaml:"script"`
	BeforeScript []string `yaml:"before_script"`
	AfterScript  []string `yaml:"after_script"`
}

func loadAction(path string) (actionFile, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return actionFile{}, fmt.Errorf("read %s: %w", path, err)
	}
	var a actionFile
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	if err := dec.Decode(&a); err != nil {
		return actionFile{}, fmt.Errorf("parse %s: %w", path, err)
	}
	if len(a.Inputs) == 0 {
		return actionFile{}, fmt.Errorf("%s declares no inputs", path)
	}
	return a, nil
}

// loadComponent reads a GitLab CI component: the first document is the `spec:`
// block, the second is the job the component generates.
func loadComponent(path string) (componentFile, componentJob, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return componentFile{}, componentJob{}, fmt.Errorf("read %s: %w", path, err)
	}
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	var spec componentFile
	if err := dec.Decode(&spec); err != nil {
		return componentFile{}, componentJob{}, fmt.Errorf("parse %s spec: %w", path, err)
	}
	if len(spec.Spec.Inputs) == 0 {
		return componentFile{}, componentJob{}, fmt.Errorf("%s declares no spec.inputs", path)
	}
	// The job document's top level is the job name; the component defines one.
	var jobs map[string]componentJob
	if err := dec.Decode(&jobs); err != nil {
		return componentFile{}, componentJob{}, fmt.Errorf("parse %s job: %w", path, err)
	}
	if len(jobs) != 1 {
		return componentFile{}, componentJob{}, fmt.Errorf("%s defines %d jobs; a component defines one", path, len(jobs))
	}
	for _, job := range jobs {
		return spec, job, nil
	}
	return spec, componentJob{}, nil
}
