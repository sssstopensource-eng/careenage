// Package guard holds the run identity: the single fact that makes it
// impossible to point a run at a real cluster.
//
// On bed creation a random run ID is written into the cluster and a copy is kept
// locally with mode 0600. Before every write, Verify checks that the cluster
// still carries the matching ID (and three other facts). A real cluster cannot
// hold the ID, so a run can never be repointed at one.
package guard

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// Identity ties a local process to exactly one bed.
type Identity struct {
	// RunID is a random per-run identifier. It exists only in this bed.
	RunID string `json:"runID"`
	// BedName is the bed (and cluster) name.
	BedName string `json:"bedName"`
	// Nodes is the exact set of node names this bed must have.
	Nodes []string `json:"nodes"`
	// Minor is the expected API server minor.
	Minor string `json:"minor"`
	// LabelKey is the fully-qualified label key the run ID is written under,
	// e.g. "platform.acme.example/run-id".
	LabelKey string `json:"labelKey"`
}

// NewRunID returns a random 128-bit run ID as lowercase hex.
func NewRunID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("generate run id: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}

// New builds a fresh identity for a bed.
func New(bedName, minor, labelKey string, nodes []string) (*Identity, error) {
	id, err := NewRunID()
	if err != nil {
		return nil, err
	}
	return &Identity{
		RunID:    id,
		BedName:  bedName,
		Nodes:    append([]string(nil), nodes...),
		Minor:    minor,
		LabelKey: labelKey,
	}, nil
}

// Save writes the identity to path with mode 0600, creating the parent directory
// with mode 0700. The local copy is what a later command loads to re-verify.
func (i *Identity) Save(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create identity dir: %w", err)
	}
	raw, err := json.MarshalIndent(i, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal identity: %w", err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		return fmt.Errorf("write identity: %w", err)
	}
	return nil
}

// Load reads a saved identity.
func Load(path string) (*Identity, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read identity %s: %w", path, err)
	}
	var i Identity
	if err := json.Unmarshal(raw, &i); err != nil {
		return nil, fmt.Errorf("parse identity %s: %w", path, err)
	}
	if i.RunID == "" {
		return nil, fmt.Errorf("identity %s has no runID", path)
	}
	return &i, nil
}
