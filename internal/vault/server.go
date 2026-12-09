package vault

import (
	"context"
	"fmt"
	"slices"
)

// ServerSecrets reads the server's own secret. First it checks that the
// server's token reaches no target secret: a policy that does would let a
// compromised server read deployment secrets, so the server refuses to start.
// targets are the configured target ids; a glob policy such as targets/app-*
// would pass a check of a made-up id alone.
func ServerSecrets(ctx context.Context, c *Client, l Layout, targets []string) (map[string]string, error) {
	for _, id := range append([]string{"x"}, targets...) {
		p := DataPath(l.Target(id))
		caps, err := c.Capabilities(ctx, p)
		if err != nil {
			return nil, err
		}
		if !slices.Equal(caps, []string{"deny"}) {
			return nil, fmt.Errorf("the server's Vault token has %v on %s; its policy must not reach target secrets (a root token is refused too)", caps, p)
		}
	}
	data, err := c.Read(ctx, l.Server())
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for k := range data {
		v, err := String(data, l.Server(), k, false)
		if err != nil {
			return nil, err
		}
		out[k] = v
	}
	return out, nil
}
