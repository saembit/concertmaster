// Package client builds authenticated Connect clients shared by the CLI, the TUI and chairs.
package client

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"connectrpc.com/connect"
	"github.com/saembit/concertmaster/gen/concertmaster/v1/cmv1connect"
)

const requestTimeout = 30 * time.Second

// Config says where the server is and how to authenticate
type Config struct {
	ServerURL string
	Token     string
}

// Clients bundles every service client
type Clients struct {
	Performances cmv1connect.PerformanceServiceClient
	Chairs       cmv1connect.ChairServiceClient
	Scores       cmv1connect.ScoreServiceClient
}

// New validates cfg and returns clients that send the bearer token on every call
func New(cfg Config) (Clients, error) {
	base, err := normalizeURL(cfg.ServerURL)
	if err != nil {
		return Clients{}, err
	}
	httpClient := &http.Client{Timeout: requestTimeout}
	opts := connect.WithInterceptors(bearer(cfg.Token))
	return Clients{
		Performances: cmv1connect.NewPerformanceServiceClient(httpClient, base, opts),
		Chairs:       cmv1connect.NewChairServiceClient(httpClient, base, opts),
		Scores:       cmv1connect.NewScoreServiceClient(httpClient, base, opts),
	}, nil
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
