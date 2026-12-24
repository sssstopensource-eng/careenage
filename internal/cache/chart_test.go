package cache

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestOCI: the reference has to be the one helm can install from, which means the
// cache's endpoint and the chart's path, with no doubled slash.
func TestOCI(t *testing.T) {
	got := OCI("127.0.0.1:5000", "/careenage/charts/crossplane")
	if want := "oci://127.0.0.1:5000/careenage/charts/crossplane"; got != want {
		t.Errorf("OCI = %q, want %q", got, want)
	}
}

// TestVerifyReadsTheLayers pins the assertion against a stub registry, so it needs
// no cache to run: the manifest is fetched as an OCI manifest, the pinned digest is
// looked for among the LAYERS, and a mismatch says what it found.
func TestVerifyReadsTheLayers(t *testing.T) {
	const layer = "sha256:aaa"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v2/careenage/charts/crossplane/manifests/2.5.0" {
			t.Errorf("fetching %q, want the manifest path for the chart", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if accept := r.Header.Get("Accept"); !strings.Contains(accept, "oci.image.manifest.v1") {
			t.Errorf("Accept = %q, want the OCI manifest media type", accept)
		}
		io.WriteString(w, `{"layers":[{"digest":"`+layer+`","mediaType":"application/vnd.cncf.helm.chart.content.v1.tar+gzip"}]}`)
	}))
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")

	if err := Verify(context.Background(), host, "careenage/charts/crossplane", "2.5.0", layer); err != nil {
		t.Errorf("the pinned digest must verify: %v", err)
	}

	err := Verify(context.Background(), host, "careenage/charts/crossplane", "2.5.0", "sha256:wrong")
	if err == nil {
		t.Fatal("a digest the artifact does not carry must fail")
	}
	if !strings.Contains(err.Error(), layer) {
		t.Errorf("the failure should report what it found (%s), got %v", layer, err)
	}
}

// TestVerifyReportsAMissingChart: an artifact that is not in the cache is a
// failure with a status, not a panic or an empty comparison.
func TestVerifyReportsAMissingChart(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")

	err := Verify(context.Background(), host, "careenage/charts/absent", "1.0.0", "sha256:aaa")
	if err == nil {
		t.Fatal("a chart that is not in the cache must fail")
	}
	if !strings.Contains(err.Error(), "404") {
		t.Errorf("the failure should report the status, got %v", err)
	}
}
