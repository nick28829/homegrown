package workload

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"

	"github.com/containerd/containerd/v2/core/images"
	"github.com/containerd/containerd/v2/core/remotes"
	"github.com/containerd/containerd/v2/core/remotes/docker"
	"github.com/distribution/reference"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"

	"homegrown.tech/internal/garden"
)

// resolver talks to registries. The login is only sent to its own registry.
func resolver(login *garden.Registry) remotes.Resolver {
	if login == nil {
		return docker.NewResolver(docker.ResolverOptions{})
	}
	host := login.Host
	if host == "docker.io" {
		host = "registry-1.docker.io"
	}
	auth := docker.NewDockerAuthorizer(docker.WithAuthCreds(func(to string) (string, string, error) {
		if to == host {
			return login.User, login.Password, nil
		}
		return "", "", nil
	}))
	return docker.NewResolver(docker.ResolverOptions{Hosts: docker.ConfigureDefaultRegistries(docker.WithAuthorizer(auth))})
}

// Registry looks up images in their registries.
type Registry struct{}

// Find returns the image by its content and the architectures it runs on.
func (Registry) Find(ctx context.Context, image string, login *garden.Registry) (string, []string, error) {
	named, err := reference.ParseDockerRef(image)
	if err != nil {
		return "", nil, errors.New("this is not the name of an image")
	}
	resolver := resolver(login)
	name, desc, err := resolver.Resolve(ctx, named.String())
	if err != nil {
		return "", nil, err
	}
	pinned, err := reference.WithDigest(reference.TrimNamed(named), desc.Digest)
	if err != nil {
		return "", nil, err
	}
	fetcher, err := resolver.Fetcher(ctx, name)
	if err != nil {
		return "", nil, err
	}
	read := func(d ocispec.Descriptor, v any) error {
		r, err := fetcher.Fetch(ctx, d)
		if err != nil {
			return err
		}
		defer func() { _ = r.Close() }()
		raw, err := io.ReadAll(io.LimitReader(r, 8<<20))
		if err != nil {
			return err
		}
		if d.Digest.Algorithm().FromBytes(raw) != d.Digest {
			return errors.New("the registry sent something else")
		}
		return json.Unmarshal(raw, v)
	}
	var archs []string
	add := func(p *ocispec.Platform) {
		if p != nil && p.OS == "linux" && !slices.Contains(archs, p.Architecture) {
			archs = append(archs, p.Architecture)
		}
	}
	if images.IsIndexType(desc.MediaType) {
		var index ocispec.Index
		if err := read(desc, &index); err != nil {
			return "", nil, err
		}
		for _, m := range index.Manifests {
			add(m.Platform)
		}
	} else {
		var m ocispec.Manifest
		if err := read(desc, &m); err != nil {
			return "", nil, err
		}
		var p ocispec.Platform
		if err := read(m.Config, &p); err != nil {
			return "", nil, err
		}
		add(&p)
	}
	if len(archs) == 0 {
		return "", nil, fmt.Errorf("it does not run on Linux")
	}
	return pinned.String(), archs, nil
}
