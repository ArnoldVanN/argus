package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strconv"

	"connectrpc.com/connect"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/rs/zerolog/log"
	"golang.org/x/sync/errgroup"

	"github.com/ArnoldVanN/argus/apps/server/internal/monitor/scheduler"
	"github.com/ArnoldVanN/argus/packages/protos/gen/go/argus/agent/v1/agentv1connect"
)

func runAgent(ctx context.Context) error {
	server, token := os.Getenv("ARGUS_AGENT_URL"), os.Getenv("ARGUS_AGENT_TOKEN")
	u, err := url.Parse(server)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return errors.New("ARGUS_AGENT_URL must be the http or https URL of argus's public API")
	}
	if token == "" {
		return errors.New("ARGUS_AGENT_TOKEN must be the token of the agent's region")
	}
	if u.Scheme == "http" {
		log.Warn().Msg("ARGUS_AGENT_URL is not https, so the token and the secrets of endpoints are only encrypted if the network does it")
	}
	opsPort, err := strconv.Atoi(envOr("ARGUS_OPS_PORT", "9090"))
	if err != nil {
		return fmt.Errorf("ARGUS_OPS_PORT: %w", err)
	}

	agent := scheduler.NewAgent(agentv1connect.NewAgentServiceClient(http.DefaultClient, server, connect.WithInterceptors(withToken(token))), version)
	ops := http.NewServeMux()
	ops.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("ok")) })
	ops.HandleFunc("/readyz", func(w http.ResponseWriter, _ *http.Request) {
		if !agent.Synced() {
			http.Error(w, "argus unreachable", http.StatusServiceUnavailable)
			return
		}
		w.Write([]byte("ok"))
	})
	ops.Handle("/metrics", promhttp.Handler())

	g, ctx := errgroup.WithContext(ctx)
	serve(ctx, g, "ops", opsPort, ops)
	g.Go(func() error { return agent.Run(ctx) })
	log.Info().Str("version", version).Str("argus", u.Redacted()).Msg("agent started")
	return g.Wait()
}

func withToken(token string) connect.UnaryInterceptorFunc {
	return func(next connect.UnaryFunc) connect.UnaryFunc {
		return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
			req.Header().Set("Authorization", "Bearer "+token)
			return next(ctx, req)
		}
	}
}
