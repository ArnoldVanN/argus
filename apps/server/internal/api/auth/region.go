package auth

import (
	"context"
	"errors"
	"strings"

	"connectrpc.com/connect"
	"github.com/rs/zerolog/log"

	"github.com/ArnoldVanN/argus/apps/server/internal/store/regions"
)

type regionKey struct{}

// Region returns the region whose token the call was made with.
func Region(ctx context.Context) string {
	r, _ := ctx.Value(regionKey{}).(string)
	return r
}

// NewRegionInterceptor admits calls with the token of a region.
func NewRegionInterceptor(store *regions.Store) *Interceptor {
	return &Interceptor{verify: func(ctx context.Context, header string) (context.Context, error) {
		token, _ := strings.CutPrefix(header, "Bearer ")
		region, err := store.Authenticate(ctx, token)
		if errors.Is(err, regions.ErrInvalidToken) {
			return nil, connect.NewError(connect.CodeUnauthenticated, err)
		}
		if err != nil {
			// Agents exit on CodeUnauthenticated, and retry on this.
			log.Error().Err(err).Msg("region token check failed")
			return nil, connect.NewError(connect.CodeUnavailable, errors.New("checking the region token failed"))
		}
		return context.WithValue(ctx, regionKey{}, region), nil
	}}
}
