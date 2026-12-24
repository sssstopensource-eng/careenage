package replay

import "fmt"

// For returns the replay plugin for a declared name, or an error for one this
// version cannot honour (so a declared replay is never a silent no-op).
func For(name string) (Plugin, error) {
	switch name {
	case "helm":
		return Helm{}, nil
	case "terraform":
		return Terraform{}, nil
	case "topology":
		return Topology{}, nil
	default:
		return nil, fmt.Errorf("unknown replay %q", name)
	}
}

// Names lists the replays this build ships.
func Names() []string { return []string{"helm", "terraform", "topology"} }
