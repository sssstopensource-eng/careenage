package replay

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/forrestthomas/careenage/internal/execx"
)

// DefaultKinds are the object kinds a replay observes by default: the workloads
// and their configuration. Pods and ReplicaSets are deliberately excluded - a
// rollout replaces them on purpose, so watching them would drown the comparison
// in churn that is not a break.
var DefaultKinds = []string{
	"deployments", "statefulsets", "daemonsets", "services",
	"configmaps", "serviceaccounts",
}

// KubectlObserver reads the live state through the guarded kubectl path. It never
// reads Secrets: the state a replay compares carries no secret data.
type KubectlObserver struct {
	Guard     *execx.Guard
	Namespace string
	// Kinds overrides DefaultKinds when set.
	Kinds []string
}

// Observe implements Observer.
func (o KubectlObserver) Observe(ctx context.Context) (State, error) {
	if o.Guard == nil {
		return State{}, fmt.Errorf("observer has no guarded kubectl path")
	}
	kinds := o.Kinds
	if len(kinds) == 0 {
		kinds = DefaultKinds
	}
	st := State{Objects: map[string]Object{}}
	for _, kind := range kinds {
		out, err := o.Guard.Kubectl(ctx, "get", kind, "-n", o.Namespace, "-o", "json")
		if err != nil {
			// A kind this cluster does not serve is not a failure: the platform
			// may not use StatefulSets at all. Any other error is.
			if isMissingKind(err) {
				continue
			}
			return State{}, fmt.Errorf("observe %s: %w", kind, err)
		}
		if err := addItems(st, out); err != nil {
			return State{}, fmt.Errorf("observe %s: %w", kind, err)
		}
	}
	return st, nil
}

func addItems(st State, raw []byte) error {
	var list struct {
		Items []json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		return fmt.Errorf("parse list: %w", err)
	}
	for _, item := range list.Items {
		var meta struct {
			APIVersion string `json:"apiVersion"`
			Kind       string `json:"kind"`
			Metadata   struct {
				Name       string `json:"name"`
				Namespace  string `json:"namespace"`
				UID        string `json:"uid"`
				Generation int64  `json:"generation"`
			} `json:"metadata"`
		}
		if err := json.Unmarshal(item, &meta); err != nil {
			return fmt.Errorf("parse item: %w", err)
		}
		if meta.Metadata.Name == "" {
			return fmt.Errorf("an item has no name")
		}
		hash, err := ObjectHash(item)
		if err != nil {
			return err
		}
		obj := Object{
			APIVersion: meta.APIVersion,
			Kind:       meta.Kind,
			Namespace:  meta.Metadata.Namespace,
			Name:       meta.Metadata.Name,
			UID:        meta.Metadata.UID,
			Generation: meta.Metadata.Generation,
			Hash:       hash,
		}
		st.Objects[obj.Key()] = obj
	}
	return nil
}

// isMissingKind reports whether an error means the API server does not serve the
// requested resource type (as opposed to a read that failed).
func isMissingKind(err error) bool {
	msg := err.Error()
	return strings.Contains(msg, "doesn't have a resource type") ||
		strings.Contains(msg, "the server could not find the requested resource")
}
