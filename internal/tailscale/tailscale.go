// Package tailscale talks to the Tailscale API for one purpose: to add a
// Salvo machine to the user's tailnet without a click. It is optional. Without
// an API key, Salvo runs `tailscale up` on the machine and opens its login
// link in the browser.
package tailscale

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// SecretKey is where the API key lives in Salvo's secret store.
const SecretKey = "tailscale/api-key"

// KeysURL is the page where a user makes an API access token.
const KeysURL = "https://login.tailscale.com/admin/settings/keys"

// Client calls the Tailscale API with an API access token.
type Client struct {
	Key string
	// Base is the API root. Tests change it.
	Base string
	HTTP *http.Client
}

// New makes a client for an API access token (it starts with "tskey-api-").
func New(key string) *Client {
	return &Client{Key: strings.TrimSpace(key), Base: "https://api.tailscale.com/api/v2", HTTP: &http.Client{Timeout: 20 * time.Second}}
}

// ErrUnauthorized means that Tailscale did not accept the key. API access
// tokens end after 90 days at most.
var ErrUnauthorized = errors.New("Tailscale did not accept the API key. Keys end after 90 days: make a new one")

func (c *Client) do(ctx context.Context, method, path string, body, out any) error {
	var rd io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.Base+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.Key)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("cannot reach Tailscale: %w", err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	switch {
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return ErrUnauthorized
	case resp.StatusCode >= 300:
		var e struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(data, &e)
		if e.Message == "" {
			e.Message = resp.Status
		}
		return fmt.Errorf("Tailscale said: %s", e.Message)
	}
	if out != nil {
		return json.Unmarshal(data, out)
	}
	return nil
}

// Device is one computer in the tailnet.
type Device struct {
	ID               string `json:"id"`
	NodeID           string `json:"nodeId"`
	Hostname         string `json:"hostname"`
	Name             string `json:"name"` // the MagicDNS name
	KeyExpiryDisable bool   `json:"keyExpiryDisabled"`
}

// Devices lists the tailnet. It also serves as the check that the key works.
func (c *Client) Devices(ctx context.Context) ([]Device, error) {
	var out struct {
		Devices []Device `json:"devices"`
	}
	if err := c.do(ctx, http.MethodGet, "/tailnet/-/devices", nil, &out); err != nil {
		return nil, err
	}
	return out.Devices, nil
}

// AuthKey makes a key that adds exactly one device to the tailnet, approved
// in advance. The key works once and for 10 minutes.
func (c *Client) AuthKey(ctx context.Context, description string) (string, error) {
	body := map[string]any{
		"capabilities": map[string]any{"devices": map[string]any{"create": map[string]any{
			"reusable": false, "ephemeral": false, "preauthorized": true,
		}}},
		"expirySeconds": 600,
		"description":   description,
	}
	var out struct {
		Key string `json:"key"`
	}
	if err := c.do(ctx, http.MethodPost, "/tailnet/-/keys", body, &out); err != nil {
		return "", err
	}
	if out.Key == "" {
		return "", errors.New("Tailscale returned no key")
	}
	return out.Key, nil
}

// find returns the device with the given host name. A tailnet can hold an
// old device with the same host name; the newest ID wins.
func (c *Client) find(ctx context.Context, hostname string) (*Device, error) {
	devs, err := c.Devices(ctx)
	if err != nil {
		return nil, err
	}
	var hit *Device
	for i := range devs {
		d := &devs[i]
		short, _, _ := strings.Cut(d.Name, ".")
		if strings.EqualFold(d.Hostname, hostname) || strings.EqualFold(short, hostname) {
			if hit == nil || d.ID > hit.ID {
				hit = d
			}
		}
	}
	return hit, nil
}

// DisableKeyExpiry tells Tailscale to keep the device in the tailnet for
// good. Without it a device drops out after 180 days.
func (c *Client) DisableKeyExpiry(ctx context.Context, hostname string) error {
	d, err := c.find(ctx, hostname)
	if err != nil {
		return err
	}
	if d == nil {
		return fmt.Errorf("the tailnet has no device named %s", hostname)
	}
	if d.KeyExpiryDisable {
		return nil
	}
	return c.do(ctx, http.MethodPost, "/device/"+d.ID+"/key", map[string]any{"keyExpiryDisabled": true}, nil)
}

// Remove deletes the device with the given host name from the tailnet. A
// missing device is not an error.
func (c *Client) Remove(ctx context.Context, hostname string) error {
	d, err := c.find(ctx, hostname)
	if err != nil || d == nil {
		return err
	}
	return c.do(ctx, http.MethodDelete, "/device/"+d.ID, nil, nil)
}
