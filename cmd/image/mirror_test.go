package image

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"oras.land/oras-go/v2/registry/remote"
)

func TestParseMirror(t *testing.T) {
	tests := []struct {
		in      string
		want    *Mirror
		wantErr bool
	}{
		{in: "", want: nil},
		{in: "  ", want: nil},
		{in: "images.metal-stack.io", want: &Mirror{Host: "images.metal-stack.io"}},
		{in: "https://images.metal-stack.io", want: &Mirror{Host: "images.metal-stack.io"}},
		{in: "http://images.metal-stack.io", want: &Mirror{Host: "images.metal-stack.io", PlainHTTP: true}},
		{in: "http://images.metal-stack.io/", want: &Mirror{Host: "images.metal-stack.io", PlainHTTP: true}},
		{in: "http://10.0.0.1:9004", want: &Mirror{Host: "10.0.0.1:9004", PlainHTTP: true}},
		{in: "http://images.metal-stack.io/v2", wantErr: true},
		{in: "images.metal-stack.io/ghcr.io", wantErr: true},
		{in: "http://", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			got, err := ParseMirror(tt.in)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("expected error, got %+v", got)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if tt.want == nil {
				if got != nil {
					t.Fatalf("expected no mirror, got %+v", got)
				}
				return
			}
			if got == nil || *got != *tt.want {
				t.Fatalf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}

// These test vectors must be kept in sync with metal-image-cache-sync,
// which stores the artifacts under the mirrored reference.
func TestMirrorReference(t *testing.T) {
	const digest = "sha256:b5b2b2c507a0944348e0303114d8d93aaaa081732b86451d9bce1f432a537bc7"
	m := &Mirror{Host: "images.metal-stack.io"}

	tests := []struct {
		origin  string
		want    string
		wantErr bool
	}{
		{
			origin: "oci://ghcr.io/metal-stack/os/ubuntu:24.04",
			want:   "images.metal-stack.io/ghcr.io/metal-stack/os/ubuntu:24.04",
		},
		{
			origin: "ghcr.io/metal-stack/os/debian:13-stable",
			want:   "images.metal-stack.io/ghcr.io/metal-stack/os/debian:13-stable",
		},
		{
			origin: "oci://ghcr.io/metal-stack/os/ubuntu@" + digest,
			want:   "images.metal-stack.io/ghcr.io/metal-stack/os/ubuntu@" + digest,
		},
		{
			origin: "oci://registry.example.com/ubuntu:24.04",
			want:   "images.metal-stack.io/registry.example.com/ubuntu:24.04",
		},
		{
			// a port is not allowed in a repository path
			origin:  "oci://registry.example.com:5000/os/ubuntu:24.04",
			wantErr: true,
		},
		{
			origin:  "oci://ghcr.io/metal-stack/os/ubuntu",
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.origin, func(t *testing.T) {
			got, err := m.Reference(tt.origin)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("expected error, got %q", got)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Fatalf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func testRepoAt(t *testing.T, host, repository string) *remote.Repository {
	t.Helper()
	repo, err := remote.NewRepository(host + "/" + repository)
	if err != nil {
		t.Fatal(err)
	}
	repo.PlainHTTP = true
	return repo
}

// testMirror starts a registry which serves the given origin repository with an os image
// containing hostname, tagged with tag, and returns the mirror.
func testMirror(t *testing.T, originRepository, tag, hostname string) *Mirror {
	t.Helper()
	host := testRegistry(t)
	repo := testRepoAt(t, host, originRepository)
	layer := push(t, repo, OSImageLayerMediaType, osImage(t, hostname))
	manifest := pushManifest(t, repo, layer)
	if err := repo.Tag(context.Background(), manifest, tag); err != nil {
		t.Fatal(err)
	}
	return &Mirror{Host: host, PlainHTTP: true}
}

func TestBurnOCIFromMirror(t *testing.T) {
	// the origin registry does not exist, the image must be served by the mirror
	mirror := testMirror(t, "ghcr.io/metal-stack/os/ubuntu", "24.04", "mirror\n")

	destination := t.TempDir()
	if err := NewImage(slog.Default()).BurnOCI(context.Background(), destination, "oci://ghcr.io/metal-stack/os/ubuntu:24.04", mirror); err != nil {
		t.Fatal(err)
	}
	assertHostname(t, destination, "mirror\n")
}

func TestBurnOCIFallsBackToOrigin(t *testing.T) {
	origin := testRegistry(t)
	repo := testRepo(t, origin)
	tag(t, repo, pushManifest(t, repo, push(t, repo, OSImageLayerMediaType, osImage(t, "origin\n"))), "24.04")
	ref := "oci://" + origin + "/os/ubuntu:24.04"

	tests := map[string]*Mirror{
		"mirror without the image": testMirror(t, "ghcr.io/metal-stack/os/ubuntu", "24.04", "mirror\n"),
		"mirror not reachable":     {Host: unusedAddress(t), PlainHTTP: true},
		"mirror with server error": {Host: failingRegistry(t), PlainHTTP: true},
	}
	for name, mirror := range tests {
		t.Run(name, func(t *testing.T) {
			destination := t.TempDir()
			if err := NewImage(slog.Default()).BurnOCI(context.Background(), destination, ref, mirror); err != nil {
				t.Fatal(err)
			}
			assertHostname(t, destination, "origin\n")
		})
	}
}

// TestOpenMirroredOSImageLayerErrors checks the errors on which BurnOCI falls back to the origin
// for an origin which can be mirrored, the origin in TestBurnOCIFallsBackToOrigin contains a port.
func TestOpenMirroredOSImageLayerErrors(t *testing.T) {
	const ref = "oci://ghcr.io/metal-stack/os/ubuntu:24.04"

	tests := map[string]*Mirror{
		"tag missing on mirror":    testMirror(t, "ghcr.io/metal-stack/os/ubuntu", "26.04", "mirror\n"),
		"repository missing":       testMirror(t, "ghcr.io/metal-stack/os/debian", "24.04", "mirror\n"),
		"mirror not reachable":     {Host: unusedAddress(t), PlainHTTP: true},
		"mirror with server error": {Host: failingRegistry(t), PlainHTTP: true},
	}
	for name, mirror := range tests {
		t.Run(name, func(t *testing.T) {
			_, rc, err := openMirroredOSImageLayer(context.Background(), mirror, ref)
			if err == nil {
				_ = rc.Close()
				t.Fatal("expected error")
			}
		})
	}
}

// unusedAddress returns a loopback address on which nothing listens.
func unusedAddress(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	return addr
}

// failingRegistry returns the address of a registry which responds with an internal server error.
func failingRegistry(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	return strings.TrimPrefix(srv.URL, "http://")
}
