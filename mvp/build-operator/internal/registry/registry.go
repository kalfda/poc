// Package registry talks to container registries on behalf of the build
// operator: tag-to-digest resolution and file extraction from image
// layers - always via registry API reads, never by executing an image.
package registry

import (
	"archive/tar"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/remote"
)

// Client resolves refs and reads image content.
type Client struct {
	// InsecureHosts are accessed without TLS verification (the SNO
	// internal registry's default route serves a cluster-CA cert).
	InsecureHosts map[string]bool
}

// New builds a client; hosts matching KALFDA_INSECURE_REGISTRIES (comma
// separated) plus the registry default route are insecure.
func New() *Client {
	c := &Client{InsecureHosts: map[string]bool{}}
	for _, h := range strings.Split(envOr("KALFDA_INSECURE_REGISTRIES", ""), ",") {
		if h = strings.TrimSpace(h); h != "" {
			c.InsecureHosts[h] = true
		}
	}
	return c
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func (c *Client) insecure(ref string) bool {
	host := ref
	if i := strings.Index(host, "/"); i > 0 {
		host = host[:i]
	}
	if strings.Contains(host, "default-route-openshift-image-registry") {
		return true // cluster-CA served cert, prototype convenience
	}
	return c.InsecureHosts[host]
}

func (c *Client) options(ref string) []remote.Option {
	opts := []remote.Option{remote.WithAuthFromKeychain(authn.DefaultKeychain)}
	if c.insecure(ref) {
		opts = append(opts, remote.WithTransport(&http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec
		}))
	}
	return opts
}

func (c *Client) parse(ref string) (name.Reference, error) {
	opts := []name.Option{}
	if c.insecure(ref) {
		opts = append(opts, name.Insecure)
	}
	if strings.Contains(ref, "@sha256:") {
		return name.NewDigest(ref, opts...)
	}
	return name.NewTag(ref, opts...)
}

// Resolve returns the digest of a ref (tag or digest ref), formatted
// "<ref-without-tag>@sha256:...". Tags float in Runtime/Extension CRs;
// every PipelineRun is pinned to what this returns.
func (c *Client) Resolve(ctx context.Context, ref string) (string, error) {
	parsed, err := c.parse(ref)
	if err != nil {
		return "", fmt.Errorf("parse ref %q: %w", ref, err)
	}
	desc, err := remote.Head(parsed, c.options(ref)...)
	if err != nil {
		return "", fmt.Errorf("resolve %q: %w", ref, err)
	}
	return fmt.Sprintf("%s@%s", parsed.Context().Name(), desc.Digest), nil
}

// ExtractFile reads one file's content from an image's layers (a plain
// registry read - the image is never executed).
func (c *Client) ExtractFile(ctx context.Context, ref, path string) ([]byte, error) {
	parsed, err := c.parse(ref)
	if err != nil {
		return nil, fmt.Errorf("parse ref %q: %w", ref, err)
	}
	img, err := remote.Image(parsed, c.options(ref)...)
	if err != nil {
		return nil, fmt.Errorf("pull manifest %q: %w", ref, err)
	}
	layers, err := img.Layers()
	if err != nil {
		return nil, err
	}
	// walk layers last-to-first (later layers override)
	for i := len(layers) - 1; i >= 0; i-- {
		rc, err := layers[i].Uncompressed()
		if err != nil {
			continue
		}
		data, err := extractFromTar(rc, path)
		rc.Close()
		if err == errNotFound {
			continue
		}
		return data, err
	}
	return nil, fmt.Errorf("file %q not found in image %q", path, ref)
}

var errNotFound = fmt.Errorf("not found in layer")

func extractFromTar(r io.Reader, path string) ([]byte, error) {
	tr := tar.NewReader(r)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return nil, errNotFound
		}
		if err != nil {
			return nil, err
		}
		if hdr.Typeflag == tar.TypeReg && strings.TrimPrefix(hdr.Name, "/") == strings.TrimPrefix(path, "/") {
			return io.ReadAll(tr)
		}
	}
}
