package peerclip

import (
	"bytes"
	"context"
	"fmt"
	"net/http"

	"github.com/pinnnthreetriples/link-monitor/internal/adapters/localendpoint"
	"github.com/pinnnthreetriples/link-monitor/internal/core/clipshare"
)

// DeliverImage sends one bounded PNG to the confirmed peer instance.
func (p *Peer) DeliverImage(ctx context.Context, image []byte) error {
	decoded, err := clipshare.DecodePNG(image)
	if err != nil {
		return fmt.Errorf("validating image for %s: %w", p.name, err)
	}
	clipshare.Zero(decoded.Pix)
	return p.withTunnel(ctx, false, len(image), func(actx context.Context, t *tunnel, _ bool) error {
		return p.postImage(actx, t, image)
	})
}

// postImage sends the PNG through the tunnel to the peer's instance.
func (p *Peer) postImage(ctx context.Context, t *tunnel, image []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		"http://"+t.addr+"/api/clip/image", bytes.NewReader(image))
	if err != nil {
		return fmt.Errorf("building image request to %s: %w", p.name, err)
	}
	req.Header.Set("Content-Type", "image/png")
	req.Header.Set(localendpoint.TokenHeader, t.rec.Token)
	resp, err := t.client.Do(req)
	if err != nil {
		return fmt.Errorf("handing image to %s's instance: %w: %w", p.name, errTransport, err)
	}
	defer func() { _ = resp.Body.Close() }()
	return p.readAnswer(resp)
}
