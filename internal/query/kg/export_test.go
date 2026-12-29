package kg

import (
	"context"
	"time"
)

// WithDatasource routes app plugin proxy traffic through the Knowledge Graph
// datasource uid, as a configured datasources.knowledgegraph does.
func WithDatasource(uid string) Option {
	return func(c *Client) {
		c.router.configured = func(context.Context) string { return uid }
	}
}

// WithProbeTimeout overrides the routing attempt timeout.
func WithProbeTimeout(d time.Duration) Option {
	return func(c *Client) { c.router.probeTimeout = d }
}

// WithDiscoveredDatasource routes app plugin proxy traffic through the
// Knowledge Graph datasource uid, as one found by listing datasources does.
func WithDiscoveredDatasource(uid string) Option {
	return func(c *Client) {
		c.router.discover = func(context.Context) (string, probeResult) { return uid, probeOK }
	}
}
