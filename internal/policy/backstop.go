package policy

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	admissionv1 "k8s.io/api/admission/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/forrestthomas/careenage/internal/execx"
)

// Backstop is careenage's own admission webhook, registered with
// failurePolicy: Fail.
//
// It exists because the main policy engine's webhook fails open: Gatekeeper
// ships failurePolicy: Ignore, so when its webhook is unreachable the API server
// admits anything it would have refused, and a rule silently stops being
// enforced. The backstop is a second, independent webhook that denies when it
// cannot decide, so the rules it carries cannot be lost that way.
//
// It is a reference implementation of the rule set, not a copy of an engine's
// translation: it evaluates the same rules the grid pins down, in Go.

// BackstopName is the name of the webhook's own objects.
const BackstopName = "careenage-backstop"

// BackstopWebhookPrefix is the DNS name prefix of the webhook entry itself. The
// full name is "backstop.<org label domain>", because a webhook name must be a
// DNS name of at least three segments. The API server names this webhook when it
// refuses a request, which is how a denial is attributed to the backstop.
const BackstopWebhookPrefix = "backstop."

// BackstopHandler is the webhook's HTTP handler. It is deliberately free of TLS:
// the server wraps it, and a test can drive it directly.
type BackstopHandler struct {
	// Rules are the rules the backstop enforces.
	Rules []Rule
	// Params are the org values the rules need.
	Params Params
}

// Decide is the pure admission decision for one request.
//
// It fails closed in the one case that matters: an object it cannot read is not
// an object it can clear. A request with no object is a DELETE, which carries
// nothing to evaluate and is allowed - deletes are refused or permitted by RBAC,
// never by a policy that cannot see what is being removed.
func (h BackstopHandler) Decide(req *admissionv1.AdmissionRequest) (allowed bool, message string) {
	if req == nil {
		return false, BackstopName + ": refusing an admission review with no request"
	}
	if len(req.Object.Raw) == 0 {
		return true, ""
	}
	var pod corev1.Pod
	if err := json.Unmarshal(req.Object.Raw, &pod); err != nil {
		return false, fmt.Sprintf("%s: refusing a %s it could not read: %v", BackstopName, req.Kind.Kind, err)
	}
	violations := Evaluate(h.Rules, h.Params, WorkloadFromPod(&pod))
	if len(violations) == 0 {
		return true, ""
	}
	msgs := make([]string, 0, len(violations))
	for _, v := range violations {
		msgs = append(msgs, v.Message())
	}
	return false, strings.Join(msgs, "; ")
}

// ServeHTTP implements the webhook: POST /validate, plus the health endpoints
// the kubelet probes.
func (h BackstopHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/healthz", "/readyz":
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "ok\n")
		return
	case "/validate":
	default:
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	// Bounded read: a webhook that buffers an unbounded body is a way to take
	// the API server down.
	body, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil {
		http.Error(w, "read request: "+err.Error(), http.StatusBadRequest)
		return
	}
	var review admissionv1.AdmissionReview
	if err := json.Unmarshal(body, &review); err != nil {
		http.Error(w, "decode admission review: "+err.Error(), http.StatusBadRequest)
		return
	}
	allowed, message := h.Decide(review.Request)
	resp := admissionv1.AdmissionReview{
		TypeMeta: metav1.TypeMeta{APIVersion: "admission.k8s.io/v1", Kind: "AdmissionReview"},
		Response: &admissionv1.AdmissionResponse{Allowed: allowed},
	}
	if review.Request != nil {
		resp.Response.UID = review.Request.UID
	}
	if !allowed {
		resp.Response.Result = &metav1.Status{
			Code:    http.StatusForbidden,
			Message: message,
			Reason:  metav1.StatusReasonForbidden,
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

// BackstopConfig describes the fail-closed webhook a bed installs.
type BackstopConfig struct {
	// BedName names the objects; it is also the image tag's suffix.
	BedName string
	// Namespace is the run-owned namespace the webhook runs in.
	Namespace string
	// LabelDomain is the org label domain, used for the webhook's DNS name.
	LabelDomain string
	// Image is the locally built image, loaded into the nodes.
	Image string
	// Rules are the rules the backstop enforces.
	Rules []Rule
	// Params are the org values the rules need.
	Params Params
	// CertPEM, KeyPEM and CAPEM are the serving certificate, its key, and the CA
	// bundle the API server verifies it with.
	CertPEM []byte
	KeyPEM  []byte
	CAPEM   []byte
}

// BackstopObjects renders everything the fail-closed webhook needs: its TLS
// Secret, its Deployment, its Service, and the ValidatingWebhookConfiguration
// that registers it with failurePolicy: Fail.
func BackstopObjects(cfg BackstopConfig) ([]Object, error) {
	if cfg.Image == "" {
		return nil, fmt.Errorf("backstop has no image")
	}
	if len(cfg.CertPEM) == 0 || len(cfg.KeyPEM) == 0 || len(cfg.CAPEM) == 0 {
		return nil, fmt.Errorf("backstop has no serving certificate")
	}
	rules := RuleNames(cfg.Rules, Backstop)
	if len(rules) == 0 {
		return nil, fmt.Errorf("backstop has no rules to enforce")
	}
	labels := map[string]string{"app": BackstopName}

	secret := map[string]any{
		"apiVersion": "v1",
		"kind":       "Secret",
		"metadata":   map[string]any{"name": BackstopName + "-tls", "namespace": cfg.Namespace},
		"type":       "kubernetes.io/tls",
		"data": map[string]any{
			"tls.crt": base64.StdEncoding.EncodeToString(cfg.CertPEM),
			"tls.key": base64.StdEncoding.EncodeToString(cfg.KeyPEM),
		},
	}
	deployment := map[string]any{
		"apiVersion": "apps/v1",
		"kind":       "Deployment",
		"metadata":   map[string]any{"name": BackstopName, "namespace": cfg.Namespace, "labels": labels},
		"spec": map[string]any{
			"replicas": 1,
			"selector": map[string]any{"matchLabels": labels},
			"template": map[string]any{
				"metadata": map[string]any{"labels": labels},
				"spec": map[string]any{
					// The webhook's own pod is a workload in a namespace that can
					// enforce the restricted Pod Security profile (Gatekeeper's
					// chart labels its own namespace that way, and the label
					// applies to every namespace the chart is installed into), so
					// the backstop satisfies the strictest profile rather than
					// asking to be exempted from it.
					"securityContext": map[string]any{
						"runAsNonRoot":   true,
						"seccompProfile": map[string]any{"type": "RuntimeDefault"},
					},
					"containers": []any{map[string]any{
						"name":  "backstop",
						"image": cfg.Image,
						"securityContext": map[string]any{
							"allowPrivilegeEscalation": false,
							"capabilities":             map[string]any{"drop": []any{"ALL"}},
							"readOnlyRootFilesystem":   true,
						},
						// The image is loaded into the nodes, not pushed to any
						// registry, so the kubelet must not look for it in one.
						"imagePullPolicy": "Never",
						"args": []any{
							"--addr=:8443",
							"--tls-cert=/tls/tls.crt",
							"--tls-key=/tls/tls.key",
							"--rules=" + strings.Join(rules, ","),
							"--registry-host=" + cfg.Params.RegistryHost,
						},
						"ports": []any{map[string]any{"name": "https", "containerPort": 8443}},
						"readinessProbe": map[string]any{
							"httpGet":             map[string]any{"path": "/readyz", "port": 8443, "scheme": "HTTPS"},
							"initialDelaySeconds": 1,
							"periodSeconds":       2,
						},
						"volumeMounts": []any{map[string]any{
							"name": "tls", "mountPath": "/tls", "readOnly": true,
						}},
					}},
					"volumes": []any{map[string]any{
						"name":   "tls",
						"secret": map[string]any{"secretName": BackstopName + "-tls"},
					}},
				},
			},
		},
	}
	service := map[string]any{
		"apiVersion": "v1",
		"kind":       "Service",
		"metadata":   map[string]any{"name": BackstopName, "namespace": cfg.Namespace},
		"spec": map[string]any{
			"selector": labels,
			"ports":    []any{map[string]any{"name": "https", "port": 443, "targetPort": 8443}},
		},
	}
	webhook := map[string]any{
		"apiVersion": "admissionregistration.k8s.io/v1",
		"kind":       "ValidatingWebhookConfiguration",
		"metadata":   map[string]any{"name": BackstopName},
		"webhooks": []any{map[string]any{
			// A webhook name must be a DNS name of at least three segments, so
			// it is scoped under the org's own label domain.
			"name":                    BackstopWebhookPrefix + cfg.LabelDomain,
			"admissionReviewVersions": []any{"v1"},
			"sideEffects":             "None",
			// Fail closed: if the backstop cannot answer, the write is refused.
			"failurePolicy":  "Fail",
			"matchPolicy":    "Equivalent",
			"timeoutSeconds": 5,
			"clientConfig": map[string]any{
				"service": map[string]any{
					"name":      BackstopName,
					"namespace": cfg.Namespace,
					"path":      "/validate",
					"port":      443,
				},
				"caBundle": base64.StdEncoding.EncodeToString(cfg.CAPEM),
			},
			"rules": []any{map[string]any{
				"apiGroups":   []any{""},
				"apiVersions": []any{"v1"},
				"operations":  []any{"CREATE", "UPDATE"},
				"resources":   []any{"pods"},
				"scope":       "Namespaced",
			}},
			"namespaceSelector": map[string]any{
				"matchExpressions": []any{map[string]any{
					"key":      "kubernetes.io/metadata.name",
					"operator": "NotIn",
					"values":   toAny(ExemptNamespaces),
				}},
			},
		}},
	}

	var out []Object
	for _, d := range []struct {
		name string
		kind string
		doc  map[string]any
	}{
		{BackstopName + "-tls", "Secret", secret},
		{BackstopName, "Deployment", deployment},
		{BackstopName, "Service", service},
		{BackstopName, "ValidatingWebhookConfiguration", webhook},
	} {
		raw, err := marshalYAML(d.doc)
		if err != nil {
			return nil, err
		}
		out = append(out, Object{Name: d.name, Kind: d.kind, YAML: raw})
	}
	return out, nil
}

func toAny(in []string) []any {
	out := make([]any, 0, len(in))
	for _, s := range in {
		out = append(out, s)
	}
	return out
}

// BackstopImageTag is the local image tag for a bed's backstop. It is not pushed
// anywhere: the bed builds it and loads it into the nodes.
func BackstopImageTag(bedName string) string {
	return "careenage/backstop:" + bedName
}

// backstopDockerfile is written into the build context. It is a scratch image
// because the binary is static (CGO disabled): nothing else is needed, and
// nothing else should be there.
const backstopDockerfile = `FROM scratch
COPY careenage-webhook /careenage-webhook
USER 65532:65532
ENTRYPOINT ["/careenage-webhook"]
`

// BuildBackstopImage compiles the webhook for the node's platform and builds its
// image, returning the image ID.
//
// The image is built here rather than pulled, because the backstop is careenage's
// own code: a pinned upstream image cannot carry it. The build is deterministic
// in the ways that matter to a calibration - the binary is a function of the
// source (-trimpath -buildvcs=false) and the copied file's mtime is pinned - so
// the image's content digest is stable across builds of the same source.
//
// The returned value is the image ID, which is a digest of the image CONFIG and
// so also carries the build timestamp. Do NOT record it as a calibration: use
// fidelity.ImageDigest, which hashes the image's layers and is content-addressed.
func BuildBackstopImage(ctx context.Context, sourceDir, tag string) (string, error) {
	if sourceDir == "" {
		return "", fmt.Errorf("no source directory to build the backstop from")
	}
	if _, err := os.Stat(filepath.Join(sourceDir, "go.mod")); err != nil {
		return "", fmt.Errorf("source directory %s is not a Go module: %w", sourceDir, err)
	}
	ctxDir, err := os.MkdirTemp("", "careenage-backstop-build-")
	if err != nil {
		return "", fmt.Errorf("create build context: %w", err)
	}
	defer os.RemoveAll(ctxDir)

	binary := filepath.Join(ctxDir, "careenage-webhook")
	// The node runs linux; its architecture is the host's, because kind builds
	// its node containers for the host platform.
	//
	// -buildvcs=false is load-bearing, not tidiness: by default Go stamps the
	// binary with vcs.revision, vcs.time and vcs.modified, so the SAME source
	// built at a different commit (or with a dirty tree) yields different bytes,
	// a different image, and a calibration that no fresh build can satisfy.
	// With it the binary is a function of the source alone, which is what makes
	// the image ID a usable pin.
	env := []string{"GOOS=linux", "GOARCH=" + runtime.GOARCH, "CGO_ENABLED=0"}
	if _, err := execx.CommandDir(ctx, sourceDir, env, "go", "build", "-trimpath", "-buildvcs=false", "-o", binary, "./cmd/careenage-webhook"); err != nil {
		return "", fmt.Errorf("build careenage-webhook: %w", err)
	}
	dockerfile := filepath.Join(ctxDir, "Dockerfile")
	if err := os.WriteFile(dockerfile, []byte(backstopDockerfile), 0o644); err != nil {
		return "", fmt.Errorf("write Dockerfile: %w", err)
	}
	// Pin the mtimes of everything the image COPYs. A Docker layer is a tar, and
	// a tar records each entry's mtime, so a freshly built binary would give the
	// layer - and therefore the image ID - a new digest on every build even when
	// the bytes are identical. The image ID is the branch's calibration pin, so
	// without this a policy bed can never satisfy a calibration recorded from an
	// identical earlier build: `registry lint` would report drift on every check
	// for a change that is not one.
	for _, f := range []string{binary, dockerfile} {
		if err := os.Chtimes(f, fixedBuildTime, fixedBuildTime); err != nil {
			return "", fmt.Errorf("pin %s mtime: %w", f, err)
		}
	}
	if _, err := execx.Command(ctx, "docker", "build", "-t", tag, ctxDir); err != nil {
		return "", fmt.Errorf("build backstop image: %w", err)
	}
	out, err := execx.Command(ctx, "docker", "image", "inspect", "--format", "{{.Id}}", tag)
	if err != nil {
		return "", fmt.Errorf("read backstop image id: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}

// fixedBuildTime is the mtime pinned onto the backstop image's build context, so
// the image ID is a function of the source and nothing else. It is an arbitrary
// constant, not a meaningful date.
var fixedBuildTime = time.Unix(0, 0).UTC()
