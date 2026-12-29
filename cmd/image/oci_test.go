package image

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"log/slog"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/registry"
	lz4 "github.com/pierrec/lz4/v4"

	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"oras.land/oras-go/v2/registry/remote"
)

func TestIsOCI(t *testing.T) {
	tests := map[string]bool{
		"oci://ghcr.io/metal-stack/ubuntu:24.04":                       true,
		"oci://localhost:5000/os@sha256:abc":                           true,
		"https://images.metal-stack.io/ubuntu/24.04/img.tar.lz4":       false,
		"http://images.metal-stack.io/ubuntu/24.04/img.tar.lz4":        false,
		"ghcr.io/metal-stack/ubuntu:24.04":                             false,
		"https://images.metal-stack.io/oci://ubuntu/24.04/img.tar.lz4": false,
	}
	for url, want := range tests {
		if got := IsOCI(url); got != want {
			t.Errorf("IsOCI(%q) = %v, want %v", url, got, want)
		}
	}
}

func TestIsLoopback(t *testing.T) {
	tests := map[string]bool{
		"localhost":      true,
		"localhost:5000": true,
		"127.0.0.1":      true,
		"127.0.0.1:5000": true,
		"[::1]:5000":     true,
		"ghcr.io":        false,
		"10.0.0.1:5000":  false,
		"localhost.io":   false,
	}
	for registry, want := range tests {
		if got := isLoopback(registry); got != want {
			t.Errorf("isLoopback(%q) = %v, want %v", registry, got, want)
		}
	}
}

func TestNewRepositoryRequiresTagOrDigest(t *testing.T) {
	if _, err := newRepository("localhost:5000/os/ubuntu"); err == nil {
		t.Fatal("expected error for reference without tag or digest")
	}
}

// testRegistry starts an in-memory OCI registry and returns its host:port.
func testRegistry(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(registry.New(registry.Logger(log.New(io.Discard, "", 0))))
	t.Cleanup(srv.Close)
	return strings.TrimPrefix(srv.URL, "http://")
}

func testRepo(t *testing.T, host string) *remote.Repository {
	t.Helper()
	repo, err := remote.NewRepository(host + "/os/ubuntu")
	if err != nil {
		t.Fatal(err)
	}
	repo.PlainHTTP = true
	return repo
}

// osImage returns a lz4 compressed tarball containing etc/hostname with the given content.
func osImage(t *testing.T, hostname string) []byte {
	t.Helper()
	uid, gid := os.Geteuid(), os.Getegid()
	var tarBuf bytes.Buffer
	tw := tar.NewWriter(&tarBuf)
	if err := tw.WriteHeader(&tar.Header{Name: "etc/", Typeflag: tar.TypeDir, Mode: 0755, Uid: uid, Gid: gid}); err != nil {
		t.Fatal(err)
	}
	if err := tw.WriteHeader(&tar.Header{Name: "etc/hostname", Typeflag: tar.TypeReg, Mode: 0644, Size: int64(len(hostname)), Uid: uid, Gid: gid}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte(hostname)); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	zw := lz4.NewWriter(&buf)
	if _, err := zw.Write(tarBuf.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func push(t *testing.T, repo *remote.Repository, mediaType string, data []byte) ocispec.Descriptor {
	t.Helper()
	desc := ocispec.Descriptor{MediaType: mediaType, Digest: digest.FromBytes(data), Size: int64(len(data))}
	if err := repo.Push(context.Background(), desc, bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	return desc
}

func pushJSON(t *testing.T, repo *remote.Repository, mediaType string, v any) ocispec.Descriptor {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return push(t, repo, mediaType, data)
}

// pushManifest pushes the given layers as an artifact manifest and returns its descriptor.
func pushManifest(t *testing.T, repo *remote.Repository, layers ...ocispec.Descriptor) ocispec.Descriptor {
	t.Helper()
	config := push(t, repo, ocispec.MediaTypeEmptyJSON, ocispec.DescriptorEmptyJSON.Data)
	return pushJSON(t, repo, ocispec.MediaTypeImageManifest, ocispec.Manifest{
		SchemaVersion: 2,
		MediaType:     ocispec.MediaTypeImageManifest,
		ArtifactType:  "application/vnd.metal-stack.os-image",
		Config:        config,
		Layers:        layers,
	})
}

func tag(t *testing.T, repo *remote.Repository, desc ocispec.Descriptor, reference string) {
	t.Helper()
	if err := repo.Tag(context.Background(), desc, reference); err != nil {
		t.Fatal(err)
	}
}

func assertHostname(t *testing.T, destination, want string) {
	t.Helper()
	got, err := os.ReadFile(filepath.Join(destination, "etc/hostname"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != want {
		t.Errorf("unexpected hostname %q, want %q", got, want)
	}
}

func TestBurnOCI(t *testing.T) {
	host := testRegistry(t)
	repo := testRepo(t, host)

	layer := push(t, repo, OSImageLayerMediaType, osImage(t, "metal\n"))
	manifest := pushManifest(t, repo, layer)
	tag(t, repo, manifest, "24.04")

	for _, ref := range []string{
		"oci://" + host + "/os/ubuntu:24.04",
		"oci://" + host + "/os/ubuntu@" + manifest.Digest.String(),
	} {
		t.Run(ref, func(t *testing.T) {
			destination := t.TempDir()
			if err := NewImage(slog.Default()).BurnOCI(context.Background(), destination, ref, nil); err != nil {
				t.Fatal(err)
			}
			assertHostname(t, destination, "metal\n")
		})
	}
}

func TestBurnOCIIndexSelectsPlatform(t *testing.T) {
	host := testRegistry(t)
	repo := testRepo(t, host)

	otherArch := "arm64"
	if runtime.GOARCH == otherArch {
		otherArch = "amd64"
	}

	other := pushManifest(t, repo, push(t, repo, OSImageLayerMediaType, osImage(t, otherArch)))
	other.Platform = &ocispec.Platform{OS: "linux", Architecture: otherArch}
	native := pushManifest(t, repo, push(t, repo, OSImageLayerMediaType, osImage(t, runtime.GOARCH)))
	native.Platform = &ocispec.Platform{OS: "linux", Architecture: runtime.GOARCH}

	index := pushJSON(t, repo, ocispec.MediaTypeImageIndex, ocispec.Index{
		SchemaVersion: 2,
		MediaType:     ocispec.MediaTypeImageIndex,
		Manifests:     []ocispec.Descriptor{other, native},
	})
	tag(t, repo, index, "multiarch")

	destination := t.TempDir()
	if err := NewImage(slog.Default()).BurnOCI(context.Background(), destination, "oci://"+host+"/os/ubuntu:multiarch", nil); err != nil {
		t.Fatal(err)
	}
	assertHostname(t, destination, runtime.GOARCH)
}

func TestBurnOCILayerSelection(t *testing.T) {
	host := testRegistry(t)
	repo := testRepo(t, host)

	img := push(t, repo, OSImageLayerMediaType, osImage(t, "metal\n"))
	other := push(t, repo, "application/vnd.oci.image.layer.v1.tar+gzip", []byte("not an os image"))

	tag(t, repo, pushManifest(t, repo, other), "none")
	tag(t, repo, pushManifest(t, repo, img, img), "two")
	tag(t, repo, pushManifest(t, repo, other, img), "mixed")

	tests := map[string]bool{"none": true, "two": true, "mixed": false}
	for reference, wantErr := range tests {
		t.Run(reference, func(t *testing.T) {
			destination := t.TempDir()
			err := NewImage(slog.Default()).BurnOCI(context.Background(), destination, "oci://"+host+"/os/ubuntu:"+reference, nil)
			if wantErr && err == nil {
				t.Fatal("expected error")
			}
			if !wantErr && err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestBurnOCIDigestMismatch(t *testing.T) {
	host := testRegistry(t)
	repo := testRepo(t, host)

	// the registry serves blobs by digest, so a manifest which declares
	// a wrong size for an existing blob is used to provoke a mismatch.
	data := osImage(t, "metal\n")
	layer := push(t, repo, OSImageLayerMediaType, data)
	layer.Size++
	tag(t, repo, pushManifest(t, repo, layer), "broken")

	destination := t.TempDir()
	if err := NewImage(slog.Default()).BurnOCI(context.Background(), destination, "oci://"+host+"/os/ubuntu:broken", nil); err == nil {
		t.Fatal("expected verification error")
	}
}

func TestBurnVerifyDetectsCorruptedStream(t *testing.T) {
	data := osImage(t, "metal\n")
	desc := ocispec.Descriptor{MediaType: OSImageLayerMediaType, Digest: digest.FromBytes([]byte("something else")), Size: int64(len(data))}

	if err := verifiedBurn(t, data, desc); err == nil {
		t.Fatal("expected digest mismatch")
	}

	desc.Digest = digest.FromBytes(data)
	if err := verifiedBurn(t, data, desc); err != nil {
		t.Fatal(err)
	}
}

func verifiedBurn(t *testing.T, data []byte, desc ocispec.Descriptor) error {
	t.Helper()
	return NewImage(slog.Default()).burnVerified(bytes.NewReader(data), desc, t.TempDir())
}
