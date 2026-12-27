package image

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"runtime"
	"strings"
	"time"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"oras.land/oras-go/v2/content"
	"oras.land/oras-go/v2/registry/remote"
)

const (
	// OCIPrefix marks an image url as reference to an OCI artifact in a registry.
	OCIPrefix = "oci://"
	// OSImageLayerMediaType is the media type of the layer which contains the lz4 compressed os image tarball.
	OSImageLayerMediaType = "application/vnd.metal-stack.os-image.tar.lz4"

	dockerManifestListMediaType = "application/vnd.docker.distribution.manifest.list.v2+json"
	dockerManifestMediaType     = "application/vnd.docker.distribution.manifest.v2+json"
)

// IsOCI returns true if the given image url references an OCI artifact.
func IsOCI(url string) bool {
	return strings.HasPrefix(url, OCIPrefix)
}

// BurnOCI streams the os image layer of the OCI artifact referenced by ref
// from the registry and unpacks it to prefix, without storing the artifact locally.
// The digest of the layer is verified after the whole stream was read.
func (i *Image) BurnOCI(ctx context.Context, prefix, ref string) error {
	i.log.Info("burn oci image", "image", ref)
	begin := time.Now()

	repo, err := newRepository(strings.TrimPrefix(ref, OCIPrefix))
	if err != nil {
		return fmt.Errorf("invalid oci image reference %s %w", ref, err)
	}

	layer, err := resolveOSImageLayer(ctx, repo)
	if err != nil {
		return fmt.Errorf("unable to resolve oci image %s %w", ref, err)
	}
	i.log.Info("burn oci image layer", "digest", layer.Digest, "size", layer.Size)

	rc, err := repo.Fetch(ctx, layer)
	if err != nil {
		return fmt.Errorf("unable to fetch oci image layer %s %w", layer.Digest, err)
	}
	defer rc.Close()

	err = i.burnVerified(rc, layer, prefix)
	if err != nil {
		return fmt.Errorf("unable to burn oci image %s %w", ref, err)
	}

	i.log.Info("burn took", "duration", time.Since(begin))
	return nil
}

// burnVerified unpacks the lz4 compressed tarball r to prefix and verifies
// that r matches size and digest of desc.
func (i *Image) burnVerified(r io.Reader, desc ocispec.Descriptor, prefix string) error {
	vr := content.NewVerifyReader(r, desc)

	err := i.burn(vr, desc.Size, prefix)
	if err != nil {
		return err
	}

	// neither the tar nor the lz4 reader are guaranteed to consume
	// trailing padding, drain it to be able to verify the digest.
	_, err = io.Copy(io.Discard, vr)
	if err != nil {
		return fmt.Errorf("unable to read layer %s %w", desc.Digest, err)
	}
	err = vr.Verify()
	if err != nil {
		return fmt.Errorf("unable to verify layer %s %w", desc.Digest, err)
	}
	return nil
}

func newRepository(ref string) (*remote.Repository, error) {
	repo, err := remote.NewRepository(ref)
	if err != nil {
		return nil, err
	}
	if repo.Reference.Reference == "" {
		return nil, fmt.Errorf("tag or digest is required")
	}
	repo.PlainHTTP = isLoopback(repo.Reference.Registry)
	return repo, nil
}

// isLoopback returns true if registry, which may contain a port, is localhost or a loopback address.
func isLoopback(registry string) bool {
	host := registry
	if h, _, err := net.SplitHostPort(registry); err == nil {
		host = h
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// resolveOSImageLayer resolves the reference of repo to the descriptor of the os image layer.
// If the reference points to an image index, the manifest for the current platform is selected.
func resolveOSImageLayer(ctx context.Context, repo *remote.Repository) (ocispec.Descriptor, error) {
	desc, err := repo.Resolve(ctx, repo.Reference.Reference)
	if err != nil {
		return ocispec.Descriptor{}, err
	}

	switch desc.MediaType {
	case ocispec.MediaTypeImageIndex, dockerManifestListMediaType:
		desc, err = selectPlatformManifest(ctx, repo, desc)
		if err != nil {
			return ocispec.Descriptor{}, err
		}
	}

	switch desc.MediaType {
	case ocispec.MediaTypeImageManifest, dockerManifestMediaType:
	default:
		return ocispec.Descriptor{}, fmt.Errorf("unsupported manifest media type %q", desc.MediaType)
	}

	raw, err := content.FetchAll(ctx, repo, desc)
	if err != nil {
		return ocispec.Descriptor{}, fmt.Errorf("unable to fetch manifest %w", err)
	}
	var manifest ocispec.Manifest
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return ocispec.Descriptor{}, fmt.Errorf("unable to parse manifest %w", err)
	}

	return selectOSImageLayer(manifest)
}

func selectPlatformManifest(ctx context.Context, repo *remote.Repository, desc ocispec.Descriptor) (ocispec.Descriptor, error) {
	raw, err := content.FetchAll(ctx, repo, desc)
	if err != nil {
		return ocispec.Descriptor{}, fmt.Errorf("unable to fetch image index %w", err)
	}
	var index ocispec.Index
	if err := json.Unmarshal(raw, &index); err != nil {
		return ocispec.Descriptor{}, fmt.Errorf("unable to parse image index %w", err)
	}
	for _, m := range index.Manifests {
		if m.Platform != nil && m.Platform.OS == "linux" && m.Platform.Architecture == runtime.GOARCH {
			return m, nil
		}
	}
	return ocispec.Descriptor{}, fmt.Errorf("no manifest found for platform linux/%s", runtime.GOARCH)
}

func selectOSImageLayer(manifest ocispec.Manifest) (ocispec.Descriptor, error) {
	var layers []ocispec.Descriptor
	for _, l := range manifest.Layers {
		if l.MediaType == OSImageLayerMediaType {
			layers = append(layers, l)
		}
	}
	if len(layers) != 1 {
		return ocispec.Descriptor{}, fmt.Errorf("expected exactly one layer with media type %s, found %d", OSImageLayerMediaType, len(layers))
	}
	return layers[0], nil
}
