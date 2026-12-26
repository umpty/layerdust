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

// Answer is what the registries say about an image.
type Answer string

const (
	// Same means that each name of the image gives exactly this image.
	Same Answer = "can be pulled again"
	// Newer means that a name gives another image by now, so that a project would start with that one.
	Newer Answer = "its name gives another image now"
	// Nowhere means that a registry does not have the image, or does not tell without a password.
	Nowhere Answer = "cannot be pulled again"
	// Here means that the image was made here, so that nobody is asked.
	Here Answer = "exists only here"
)

var errPull = errors.New("the registry was asked again")

// refusal is why an image must not go because it can be pulled, or nothing when it can.
func (a Answer) refusal() error {
	if a == Same {
		return nil
	}

	return fmt.Errorf("%w: %s", errPull, a)
}

// AskRegistry asks the registries whether they give back this image under each of its names. An older image under a name
// that has moved on does not count, also when it is still there under its hash: whoever needs it asks for the name. The
// daemon asks, without the password of the user, so a private image counts as one that cannot be pulled.
func AskRegistry(ctx context.Context, daemon *engine.Daemon, image *stock.Image) (Answer, error) {
	if image.Origin == stock.Built || image.Leftover != "" || len(image.Digests) == 0 {
		return Here, nil
	}

	names := image.Names
	if len(names) == 0 {
		names = image.Digests
	}

	for _, name := range names {
		digest, err := published(ctx, daemon, name)
		if err != nil {
			return Nowhere, err
		}

		if digest == "" {
			return Nowhere, nil
		}

		if !slices.ContainsFunc(image.Digests, func(own string) bool {
			return strings.HasSuffix(own, "@"+digest)
		}) {
			return Newer, nil
		}
	}

	return Same, nil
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
	name, _ = splitName(name)

	return name
}
