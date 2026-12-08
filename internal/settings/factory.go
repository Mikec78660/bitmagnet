package settings

import (
	"sync"

	"github.com/bitmagnet-io/bitmagnet/internal/lazy"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/fx"
	"go.uber.org/zap"
)

type FxParams struct {
	fx.In
	Pool        lazy.Lazy[*pgxpool.Pool]
	PgxPoolWait *sync.WaitGroup `name:"pgx_pool_wait"`
	Logger      *zap.SugaredLogger
}

type FxResult struct {
	fx.Out
	Manager lazy.Lazy[Manager]
}

func NewFx(p FxParams) FxResult {
	return FxResult{
		Manager: lazy.New(func() (Manager, error) {
			pool, err := p.Pool.Get()
			if err != nil {
				return nil, err
			}
			return New(Params{Pool: pool, Logger: p.Logger}), nil
		}),
	}
}
