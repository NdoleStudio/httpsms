package di

import (
	"context"
	"sync/atomic"

	"github.com/redis/go-redis/v9"
)

// Start with standalone Redis. A redirect proves the seed belongs to a cluster
// and that Redis did not execute the script, so the same check can be routed safely.
type rateLimitClusterHook struct {
	cluster   *redis.ClusterClient
	clustered atomic.Bool
}

func (h *rateLimitClusterHook) DialHook(next redis.DialHook) redis.DialHook { return next }

func (h *rateLimitClusterHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}

func (h *rateLimitClusterHook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		if cmd.Name() != "eval" {
			return next(ctx, cmd)
		}
		if !h.clustered.Load() {
			err := next(ctx, cmd)
			if err == nil {
				return nil
			}
			_, moved := redis.IsMovedError(err)
			_, ask := redis.IsAskError(err)
			if !moved && !ask {
				return err
			}
			h.clustered.Store(true)
		}
		return h.cluster.Process(ctx, rateLimitCommand{cmd})
	}
}

// MaxRetries only controls individual nodes. Allow cluster redirects but never
// replay a charge after a network error that may have lost the reply.
type rateLimitCommand struct{ redis.Cmder }

func (rateLimitCommand) NoRetry() bool { return true }
