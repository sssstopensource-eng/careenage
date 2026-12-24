// Command careenage-webhook is the fail-closed admission webhook a bed runs
// inside the cluster.
//
// It is the same rule set the rest of careenage enforces, evaluated in Go, and
// registered with failurePolicy: Fail: when it cannot answer, the API server
// refuses the write. That is the point of it - the main policy engine's webhook
// fails open, so a rule can otherwise stop being enforced without anything
// turning red.
//
// It is built from this source tree, loaded into the bed's nodes, and run with
// imagePullPolicy: Never. Nothing about it is fetched at runtime.
package main

import (
	"context"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/forrestthomas/careenage/internal/policy"
)

func main() {
	addr := flag.String("addr", ":8443", "address to listen on")
	certPath := flag.String("tls-cert", "", "path to the serving certificate")
	keyPath := flag.String("tls-key", "", "path to the serving key")
	ruleNames := flag.String("rules", "", "comma-separated rules to enforce")
	registryHost := flag.String("registry-host", "", "the org registry images must come from")
	flag.Parse()

	if err := run(*addr, *certPath, *keyPath, *ruleNames, *registryHost); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(addr, certPath, keyPath, ruleNames, registryHost string) error {
	if certPath == "" || keyPath == "" {
		return fmt.Errorf("--tls-cert and --tls-key are required")
	}
	rules, err := rulesFrom(ruleNames)
	if err != nil {
		return err
	}
	// A backstop with no rules would deny nothing while looking installed, which
	// is exactly the failure it exists to prevent.
	if len(rules) == 0 {
		return fmt.Errorf("--rules selected no rule; refusing to run as a backstop that enforces nothing")
	}

	handler := policy.BackstopHandler{Rules: rules, Params: policy.Params{RegistryHost: registryHost}}
	srv := &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()

	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", addr, err)
	}
	names := make([]string, 0, len(rules))
	for _, r := range rules {
		names = append(names, r.Name)
	}
	fmt.Fprintf(os.Stderr, "careenage backstop listening on %s, enforcing %s\n", addr, strings.Join(names, ", "))
	if err := srv.ServeTLS(ln, certPath, keyPath); err != nil && err != http.ErrServerClosed {
		return fmt.Errorf("serve: %w", err)
	}
	return nil
}

// rulesFrom resolves the rule names the backstop was told to enforce. An unknown
// name is an error: a typo must not silently reduce the rule set the webhook
// enforces.
func rulesFrom(names string) ([]policy.Rule, error) {
	if strings.TrimSpace(names) == "" {
		return nil, fmt.Errorf("--rules is required")
	}
	var out []policy.Rule
	for _, name := range strings.Split(names, ",") {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		r, err := policy.RuleByName(name)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, nil
}
