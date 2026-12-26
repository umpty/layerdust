package plan

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/umpty/layerdust/internal/engine"
	"github.com/umpty/layerdust/internal/stock"
)

// Pullable tells whether a registry gives back exactly this image, and still knows each of its names. The daemon asks,
// without the password of the user, so a private image counts as one that cannot be pulled.
func Pullable(ctx context.Context, daemon *engine.Daemon, image *stock.Image) (bool, error) {
	if image.Origin == stock.Built || image.Leftover != "" || len(image.Digests) == 0 {
		return false, nil
	}

	repositories, err := underName(ctx, daemon, image)
	if err != nil || repositories == nil {
		return false, err
	}

	if err := underHash(ctx, daemon, image, repositories); err != nil {
		return false, err
	}

	for _, found := range repositories {
		if !found {
			return false, nil
		}
	}

	return true, nil
}

// underName looks for an image under each of its names. It returns for each repository whether it was there, or nothing
// when a name is not known any more.
func underName(ctx context.Context, daemon *engine.Daemon, image *stock.Image) (map[string]bool, error) {
	repositories := make(map[string]bool)

	for _, name := range image.Names {
		digest, err := published(ctx, daemon, name)
		if err != nil || digest == "" {
			return nil, err
		}

		repositories[repository(name)] = repositories[repository(name)] || known(image, name, digest)
	}

	if len(image.Names) == 0 {
		repositories[repository(image.Digests[0])] = false
	}

	return repositories, nil
}

// underHash looks for an image under its hash where its name has moved on to a newer one.
func underHash(ctx context.Context, daemon *engine.Daemon, image *stock.Image, repositories map[string]bool) error {
	for _, name := range image.Digests {
		if found, needed := repositories[repository(name)]; !needed || found {
			continue
		}

		digest, err := published(ctx, daemon, name)
		if err != nil {
			return err
		}

		repositories[repository(name)] = known(image, name, digest)
	}

	return nil
}

func known(image *stock.Image, name, digest string) bool {
	return digest != "" && slices.ContainsFunc(image.Digests, func(own string) bool {
		return repository(own) == repository(name) && strings.HasSuffix(own, "@"+digest)
	})
}

// published returns the hash that a registry has for a name, or nothing when it does not have the name.
func published(ctx context.Context, daemon *engine.Daemon, name string) (string, error) {
	digest, err := daemon.Published(ctx, name)
	if err == nil {
		return digest, nil
	}

	refusal, refused := errors.AsType[*engine.RefusalError](err)
	if refused && !strings.Contains(strings.ToLower(refusal.Message), "toomanyrequests") {
		return "", nil
	}

	return "", fmt.Errorf("can the image be pulled again: %w", err)
}

// repository is the name of an image without its tag or hash, completed the way docker does.
func repository(name string) string {
	name, _, _ = strings.Cut(stock.FullName(name), "@")
	if colon := strings.LastIndexByte(name, ':'); colon > strings.LastIndexByte(name, '/') {
		name = name[:colon]
	}

	return name
}
