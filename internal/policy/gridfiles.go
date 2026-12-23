package policy

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// GridFile is the manifest file name a grid case is written to.
func GridFile(c Case) string { return c.Name + ".yaml" }

// CaseVerdict is a grid case as a caller outside Go reads it: the workload's
// manifest file, the reference verdict, and the rules that must be credited for
// a denial.
type CaseVerdict struct {
	// Name is the case name.
	Name string `json:"name"`
	// File is the manifest, relative to the grid directory.
	File string `json:"file"`
	// Admitted is the reference verdict.
	Admitted bool `json:"admitted"`
	// Rules are the rules the denial must be credited to, empty when admitted.
	Rules []string `json:"rules"`
	// Why is the boundary the case pins down.
	Why string `json:"why"`
}

// WriteGrid writes the value grid to dir: one Pod manifest per case, plus
// cases.json describing the expected verdicts.
//
// It exists so a caller that is not Go - the in-cluster proof, a CI adapter -
// drives the SAME grid through the API server as the offline testers, instead of
// a hand-written subset that can drift from it.
func WriteGrid(dir string) ([]CaseVerdict, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("create grid dir: %w", err)
	}
	var out []CaseVerdict
	for _, c := range Grid() {
		raw, err := marshalYAML(PodManifest(c))
		if err != nil {
			return nil, err
		}
		name := GridFile(c)
		if err := os.WriteFile(filepath.Join(dir, name), raw, 0o644); err != nil {
			return nil, fmt.Errorf("write grid manifest: %w", err)
		}
		rules := map[string]bool{}
		for _, w := range c.Want {
			if r := RuleFor(w); r != "" {
				rules[r] = true
			}
		}
		var names []string
		for r := range rules {
			names = append(names, r)
		}
		sort.Strings(names)
		out = append(out, CaseVerdict{
			Name:     c.Name,
			File:     name,
			Admitted: len(c.Want) == 0,
			Rules:    names,
			Why:      c.Why,
		})
	}
	raw, err := json.MarshalIndent(map[string]any{"cases": out}, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("encode cases.json: %w", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "cases.json"), append(raw, '\n'), 0o644); err != nil {
		return nil, fmt.Errorf("write cases.json: %w", err)
	}
	return out, nil
}

// Denied reports whether an admission message is a denial credited to a rule:
// the call was rejected AND the message names the rule. A rejection for any
// other reason is a different problem and must not score as a rule denial.
func Denied(message string, rule string) bool {
	return strings.Contains(message, rule)
}
