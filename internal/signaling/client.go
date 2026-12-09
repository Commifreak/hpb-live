// Package signaling talks to the stats endpoints of the
// nextcloud-spreed-signaling server. These endpoints only answer requests
// from localhost unless "[stats] allowed_ips" is configured, which is why
// hpb-live shares the network namespace of the HPB container.
package signaling

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/commifreak/hpb-live/internal/promparse"
)

// Welcome is the answer of /api/v1/welcome.
type Welcome struct {
	Version  string   `json:"version"`
	Features []string `json:"features"`
}

// Stats is the answer of /api/v1/stats.
type Stats struct {
	Rooms    int       `json:"rooms"`
	Sessions int       `json:"sessions"`
	MCU      *MCUStats `json:"mcu"`
}

// MCUStats is the "mcu" part of /api/v1/stats for a Janus MCU.
type MCUStats struct {
	URL        string     `json:"url"`
	Connected  bool       `json:"connected"`
	Publishers int64      `json:"publishers"`
	Clients    int64      `json:"clients"`
	Uptime     *time.Time `json:"uptime,omitempty"`
}

// Result bundles everything fetched in one poll.
type Result struct {
	Welcome    *Welcome
	Stats      *Stats
	Metrics    promparse.Families
	RawWelcome []byte
	RawStats   []byte
	RawMetrics []byte
	Errors     map[string]string
}

// Client fetches stats from the signaling server.
type Client struct {
	base string
	http *http.Client
}

// New creates a client for the given base URL (e.g. http://127.0.0.1:8081).
func New(base string, timeout time.Duration) *Client {
	return &Client{
		base: base,
		http: &http.Client{
			Timeout: timeout,
			Transport: &http.Transport{
				Proxy:               nil, // never send localhost stats requests through a proxy
				MaxIdleConnsPerHost: 4,
				IdleConnTimeout:     60 * time.Second,
			},
		},
	}
}

func (c *Client) get(ctx context.Context, path string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "hpb-live")
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		hint := ""
		if resp.StatusCode == http.StatusForbidden {
			hint = " (stats endpoints only allow localhost: run hpb-live with network_mode: \"service:<hpb>\")"
		}
		return body, fmt.Errorf("GET %s: HTTP %d%s", path, resp.StatusCode, hint)
	}
	return body, nil
}

// Fetch queries welcome, stats and metrics. Partial failures are reported in
// Result.Errors; the returned error is only set if nothing could be fetched.
func (c *Client) Fetch(ctx context.Context, withWelcome bool) (*Result, error) {
	r := &Result{Errors: map[string]string{}}
	if withWelcome {
		if body, err := c.get(ctx, "/api/v1/welcome"); err != nil {
			r.Errors["welcome"] = err.Error()
		} else {
			r.RawWelcome = body
			var w Welcome
			if err := json.Unmarshal(body, &w); err != nil {
				r.Errors["welcome"] = "decode: " + err.Error()
			} else {
				r.Welcome = &w
			}
		}
	}
	if body, err := c.get(ctx, "/api/v1/stats"); err != nil {
		r.Errors["stats"] = err.Error()
	} else {
		r.RawStats = body
		var s Stats
		if err := json.Unmarshal(body, &s); err != nil {
			r.Errors["stats"] = "decode: " + err.Error()
		} else {
			r.Stats = &s
		}
	}
	if body, err := c.get(ctx, "/metrics"); err != nil {
		r.Errors["metrics"] = err.Error()
	} else {
		r.RawMetrics = body
		r.Metrics = promparse.Parse(string(body))
	}
	if r.Stats == nil && r.Metrics == nil {
		msg := r.Errors["stats"]
		if msg == "" {
			msg = r.Errors["metrics"]
		}
		if strings.Contains(msg, "connection refused") {
			msg += " (if the HPB container was restarted or recreated, restart hpb-live too: it shares the HPB's network namespace)"
		}
		return r, fmt.Errorf("signaling server not reachable: %s", msg)
	}
	return r, nil
}
