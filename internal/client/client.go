// Package client builds authenticated Connect clients shared by the CLI, the TUI and chairs.
package client

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"connectrpc.com/connect"
	"github.com/saembit/concertmaster/gen/concertmaster/v1/cmv1connect"
)

const (
	requestTimeout = 30 * time.Second
	// performTimeout covers Perform, which fetches a score's workspace before answering
	performTimeout = 12 * time.Minute
)

// Config says where the server is and how to authenticate
type Config struct {
	ServerURL string
	Token     string
	// CACert is a PEM file trusted on top of the system roots, for a server with a private certificate
	CACert string
}

// Clients bundles every service client
type Clients struct {
	Performances cmv1connect.PerformanceServiceClient
	Chairs       cmv1connect.ChairServiceClient
	Scores       cmv1connect.ScoreServiceClient
	Fleet        cmv1connect.FleetServiceClient
	Stats        cmv1connect.StatsServiceClient
	Sectors      cmv1connect.SectorServiceClient
	// BaseURL is the normalized server URL, which chairs also use to reach the git relay
	BaseURL string
}

// New validates cfg and returns clients that send the bearer token on every call
func New(cfg Config) (Clients, error) {
	base, err := normalizeURL(cfg.ServerURL)
	if err != nil {
		return Clients{}, err
	}
	transport, err := transportFor(cfg.CACert)
	if err != nil {
		return Clients{}, err
	}
	httpClient := &http.Client{Timeout: requestTimeout, Transport: transport}
	slowClient := &http.Client{Timeout: performTimeout, Transport: transport}
	opts := connect.WithInterceptors(bearer(cfg.Token))
	return Clients{
		Performances: cmv1connect.NewPerformanceServiceClient(slowClient, base, opts),
		Chairs:       cmv1connect.NewChairServiceClient(httpClient, base, opts),
		Scores:       cmv1connect.NewScoreServiceClient(httpClient, base, opts),
		Fleet:        cmv1connect.NewFleetServiceClient(httpClient, base, opts),
		Stats:        cmv1connect.NewStatsServiceClient(httpClient, base, opts),
		Sectors:      cmv1connect.NewSectorServiceClient(httpClient, base, opts),
		BaseURL:      base,
	}, nil
}

// transportFor trusts caCert on top of the system roots, or returns the default transport
func transportFor(caCert string) (http.RoundTripper, error) {
	if caCert == "" {
		return http.DefaultTransport, nil
	}
	pool, err := LoadCAPool(caCert)
	if err != nil {
		return nil, err
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	return transport, nil
}

// LoadCAPool returns the system roots plus every certificate in the PEM file at path
func LoadCAPool(path string) (*x509.CertPool, error) {
	pem, err := os.ReadFile(path) // #nosec G304 -- operator supplied CA path
	if err != nil {
		return nil, fmt.Errorf("read CA certificate: %w", err)
	}
	pool, err := x509.SystemCertPool()
	if err != nil {
		pool = x509.NewCertPool()
	}
	if !pool.AppendCertsFromPEM(pem) {
		return nil, fmt.Errorf("no PEM certificates in %s", path)
	}
	return pool, nil
}

func normalizeURL(raw string) (string, error) {
	if raw == "" {
		return "", errors.New("server URL is required (flag --server or CM_SERVER)")
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", errors.New("server URL must look like http://host:port or https://host")
	}
	return strings.TrimRight(u.String(), "/"), nil
}

func bearer(token string) connect.UnaryInterceptorFunc {
	return func(next connect.UnaryFunc) connect.UnaryFunc {
		return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
			if token != "" {
				req.Header().Set("Authorization", "Bearer "+token)
			}
			return next(ctx, req)
		}
	}
}
