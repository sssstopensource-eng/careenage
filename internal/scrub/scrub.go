// Package scrub removes every environment variable that could let a child
// process reach a real cloud account or a real cluster, and points the AWS
// config/credentials files at /dev/null so the emulator's dummy pair is the only
// credential any tool can find.
//
// This runs before any external process (kubectl, helm, terraform, chainsaw) is
// started. It is deliberately belt-and-braces: even a tool that ignores our
// flags must not be able to authenticate to production.
package scrub

import (
	"os"
	"sort"
	"strings"
)

// prefixes are dropped outright. AWS_* would let the SDK find real credentials
// or a real endpoint; KUBE* and HELM_KUBE* could repoint kubectl/helm at a real
// cluster; TF_VAR_* could feed real cloud credentials into Terraform. GOOGLE_,
// AZURE_, ARM_ and VAULT_ are the same hazard for every other cloud and secret
// store a child process might read.
//
// DOCKER_CONTEXT is dropped because a docker context silently redirects docker
// to another daemon (often a remote one), which would move where a bed is
// created. DOCKER_HOST and its TLS companions are deliberately NOT dropped:
// docker-in-docker CI runners set them to point at their own local daemon, and a
// bed created on a genuinely remote daemon is still caught by the guard's
// loopback check.
var prefixes = []string{
	"AWS_", "KUBE", "HELM_KUBE", "TF_VAR_",
	"GOOGLE_", "AZURE_", "ARM_", "VAULT_",
	"DOCKER_CONTEXT",
}

// Env returns a scrubbed copy of env (a slice of "KEY=VALUE"), with dangerous
// variables removed and the AWS file pointers forced to /dev/null.
//
// The caller passes the environment it intends to give a child process; we never
// mutate the parent's os.Environ in place.
func Env(env []string) []string {
	out := make([]string, 0, len(env)+4)
	for _, kv := range env {
		if drop(kv) {
			continue
		}
		out = append(out, kv)
	}
	out = append(out,
		"AWS_CONFIG_FILE=/dev/null",
		"AWS_SHARED_CREDENTIALS_FILE=/dev/null",
		// Disable instance metadata so the SDK cannot borrow a role from the host
		// (EC2 on CI, or anything else).
		"AWS_EC2_METADATA_DISABLED=true",
	)
	return out
}

func drop(kv string) bool {
	key, _, ok := strings.Cut(kv, "=")
	if !ok {
		return false
	}
	for _, p := range prefixes {
		if strings.HasPrefix(key, p) {
			return true
		}
	}
	return false
}

// Current is Env(os.Environ()).
func Current() []string { return Env(os.Environ()) }

// Dropped lists the keys that Env would remove from env, sorted. Useful for
// logs and tests: we report what was scrubbed rather than what remained.
func Dropped(env []string) []string {
	var keys []string
	for _, kv := range env {
		if drop(kv) {
			key, _, _ := strings.Cut(kv, "=")
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	return keys
}
