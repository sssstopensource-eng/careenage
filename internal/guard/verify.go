package guard

import (
	"errors"
	"net"
	"net/url"
	"sort"

	"github.com/forrestthomas/careenage/internal/exitcode"
)

var errNoHost = errors.New("no host in server URL")

// Facts are what the guard reads back from the live cluster before a write.
type Facts struct {
	ServerURL string
	Nodes     []string
	Minor     string
	// RunID is the value found in the cluster under the identity's LabelKey.
	// An empty string means the cluster does not carry the label at all.
	RunID string
}

// Verify enforces the four checks that must hold before any write:
//
//  1. the API server is on loopback or a declared CI host;
//  2. the node names are the bed's;
//  3. the server minor is the expected one;
//  4. the run ID matches.
//
// A failure returns a Refused error (exit code 4) and nothing should be run.
// allowedHosts lists extra non-loopback hosts a run may use, for example a
// declared CI host; an empty list means loopback only.
func (i *Identity) Verify(f Facts, allowedHosts []string) error {
	host, err := serverHost(f.ServerURL)
	if err != nil {
		return exitcode.Refusedf("cannot parse API server URL %q: %v", f.ServerURL, err)
	}
	if !isLoopback(host) && !contains(allowedHosts, host) {
		return exitcode.Refusedf("API server host %q is not loopback or a declared CI host", host)
	}
	if !sameSet(i.Nodes, f.Nodes) {
		return exitcode.Refusedf("node set %v is not the bed's %v", sorted(f.Nodes), sorted(i.Nodes))
	}
	if f.Minor != i.Minor {
		return exitcode.Refusedf("server minor %q is not the expected %q", f.Minor, i.Minor)
	}
	if f.RunID == "" {
		return exitcode.Refusedf("cluster carries no run id under label %q", i.LabelKey)
	}
	if f.RunID != i.RunID {
		return exitcode.Refusedf("run id mismatch: cluster has %q, local has %q", f.RunID, i.RunID)
	}
	return nil
}

func serverHost(serverURL string) (string, error) {
	u, err := url.Parse(serverURL)
	if err != nil {
		return "", err
	}
	if u.Host == "" {
		return "", errNoHost
	}
	return u.Hostname(), nil
}

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback()
	}
	return false
}

func contains(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}

func sameSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	sa, sb := sorted(a), sorted(b)
	for i := range sa {
		if sa[i] != sb[i] {
			return false
		}
	}
	return true
}

func sorted(in []string) []string {
	out := append([]string(nil), in...)
	sort.Strings(out)
	return out
}
