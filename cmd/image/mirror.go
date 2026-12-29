package image

import (
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"

	"oras.land/oras-go/v2/registry"
	"oras.land/oras-go/v2/registry/remote/auth"
)

// Mirror is a registry which serves OCI artifacts of other registries,
// e.g. the partition local metal-image-cache-sync.
// An artifact <registry>/<repository>:<tag> of the origin is served by the mirror as
// <mirror>/<registry>/<repository>:<tag>.
type Mirror struct {
	// Host of the mirror registry, may contain a port.
	Host string
	// PlainHTTP is true if the mirror must be accessed via http instead of https.
	PlainHTTP bool
}

// ParseMirror parses the mirror configuration, which is a registry host with an optional port.
// If prefixed with http:// the mirror is accessed via plain http, otherwise https is used.
// An empty string means no mirror is configured, nil is returned in this case.
func ParseMirror(s string) (*Mirror, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, nil
	}

	m := &Mirror{}
	switch {
	case strings.HasPrefix(s, "http://"):
		m.PlainHTTP = true
		s = strings.TrimPrefix(s, "http://")
	case strings.HasPrefix(s, "https://"):
		s = strings.TrimPrefix(s, "https://")
	}
	s = strings.TrimSuffix(s, "/")

	ref := registry.Reference{Registry: s}
	if err := ref.ValidateRegistry(); err != nil || strings.Contains(s, "/") {
		return nil, fmt.Errorf("invalid oci mirror %q, expected a registry host with an optional port", s)
	}
	m.Host = s

	return m, nil
}

// Reference returns the reference of the given origin reference on the mirror.
// The origin reference may be prefixed with oci://.
// An error is returned if the origin cannot be expressed on the mirror,
// e.g. if the origin registry contains a port, which is not allowed in a repository path.
func (m *Mirror) Reference(origin string) (string, error) {
	origin = strings.TrimPrefix(origin, OCIPrefix)

	ref, err := registry.ParseReference(origin)
	if err != nil {
		return "", fmt.Errorf("invalid oci image reference %q %w", origin, err)
	}
	if ref.Reference == "" {
		return "", fmt.Errorf("invalid oci image reference %q tag or digest is required", origin)
	}

	mirrored := ref
	mirrored.Registry = m.Host
	mirrored.Repository = ref.Registry + "/" + ref.Repository
	if err := mirrored.Validate(); err != nil {
		return "", fmt.Errorf("oci image reference %q cannot be served by mirror %s %w", origin, m.Host, err)
	}

	return mirrored.String(), nil
}

// client returns the http client to talk to the mirror.
// It does not retry and has short timeouts until the response headers are received,
// so the origin is used quickly if the mirror is not available.
// The response body, which is the os image layer, is not limited in time.
func (m *Mirror) client() *auth.Client {
	return &auth.Client{
		Client: &http.Client{
			Transport: &http.Transport{
				Proxy: http.ProxyFromEnvironment,
				DialContext: (&net.Dialer{
					Timeout:   5 * time.Second,
					KeepAlive: 30 * time.Second,
				}).DialContext,
				TLSHandshakeTimeout:   5 * time.Second,
				ResponseHeaderTimeout: 10 * time.Second,
			},
		},
		Cache: auth.NewCache(),
	}
}
