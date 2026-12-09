package gqlmodel

import (
	"context"
	"fmt"
	"time"

	"github.com/bitmagnet-io/bitmagnet/internal/gql/gqlmodel/gen"
	"github.com/bitmagnet-io/bitmagnet/internal/lazy"
	"github.com/bitmagnet-io/bitmagnet/internal/settings"
	"github.com/bitmagnet-io/bitmagnet/internal/worker"
	"github.com/jackc/pgx/v5/pgxpool"
)

type SettingsQuery struct {
	SettingsManager settings.Manager
}

func (q SettingsQuery) CollectContentTypes(ctx context.Context) ([]string, error) {
	return q.SettingsManager.CollectContentTypes(ctx)
}

func (q SettingsQuery) CollectRules(ctx context.Context) ([]gen.CollectRule, error) {
	rules, err := q.SettingsManager.CollectRules(ctx)
	if err != nil {
		return nil, err
	}
	return collectRulesToGql(rules), nil
}

// collectRulesToGql maps stored rules to the generated GraphQL model.
func collectRulesToGql(rules []settings.CollectRule) []gen.CollectRule {
	result := make([]gen.CollectRule, len(rules))
	for i, rule := range rules {
		result[i] = gen.CollectRule{
			ContentTypes: rule.ContentTypes,
			Resolutions:  rule.Resolutions,
			Languages:    rule.Languages,
		}
	}
	return result
}

type SettingsMutation struct {
	SettingsManager settings.Manager
	PgxPool         lazy.Lazy[*pgxpool.Pool]
	Workers         worker.Registry
}

func (m SettingsMutation) SetCollectContentTypes(ctx context.Context, contentTypes []string) (*string, error) {
	return nil, m.SettingsManager.SetCollectContentTypes(ctx, contentTypes)
}

func (m SettingsMutation) SetCollectRules(ctx context.Context, rules []gen.CollectRuleInput) ([]gen.CollectRule, error) {
	converted := make([]settings.CollectRule, 0, len(rules))
	for _, rule := range rules {
		converted = append(converted, settings.CollectRule{
			ContentTypes: rule.ContentTypes,
			Resolutions:  rule.Resolutions,
			Languages:    rule.Languages,
		})
	}
	if err := m.SettingsManager.SetCollectRules(ctx, converted); err != nil {
		return nil, err
	}
	saved, err := m.SettingsManager.CollectRules(ctx)
	if err != nil {
		return nil, err
	}
	return collectRulesToGql(saved), nil
}

// OptimizeDatabase reclaims space from deleted rows by running VACUUM FULL
// ANALYZE on a dedicated connection. Workers are temporarily disabled so that
// they release their database locks for the duration; they are re-enabled
// afterwards regardless of the outcome.
func (m SettingsMutation) OptimizeDatabase(ctx context.Context) (*gen.OptimizeDatabaseResult, error) {
	pool, err := m.PgxPool.Get()
	if err != nil {
		return nil, err
	}
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Release()
	dbSize := func(c context.Context) (string, error) {
		var size string
		if err := conn.QueryRow(c, `select pg_size_pretty(pg_database_size(current_database()))`).Scan(&size); err != nil {
			return "", err
		}
		return size, nil
	}
	sizeBefore, err := dbSize(ctx)
	if err != nil {
		return nil, err
	}
	// Disable the enabled workers (remembering them) so that they stop
	// claiming new jobs and release their transactions:
	if m.Workers != nil {
		enabled := make([]string, 0)
		for _, w := range m.Workers.Workers() {
			if w.Enabled() {
				enabled = append(enabled, w.Key())
			}
		}
		if len(enabled) > 0 {
			if err := m.Workers.Disable(enabled...); err != nil {
				return nil, err
			}
			defer func() {
				_ = m.Workers.Enable(enabled...)
			}()
		}
	}
	// Give in-flight transactions a chance to complete before grabbing
	// exclusive table locks:
	deadline := time.Now().Add(60 * time.Second)
	for {
		var openTx int
		if err := conn.QueryRow(
			ctx,
			`select count(*) from pg_stat_activity
				where datname = current_database()
					and state like 'idle in transaction%'
					and pid <> pg_backend_pid()`,
		).Scan(&openTx); err != nil {
			return nil, err
		}
		if openTx == 0 || time.Now().After(deadline) {
			break
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Second):
		}
	}
	if _, err := conn.Exec(ctx, `set lock_timeout = '30s'`); err != nil {
		return nil, err
	}
	defer func() {
		// The connection returns to the shared pool, restore the default.
		_, _ = conn.Exec(context.WithoutCancel(ctx), `reset lock_timeout`)
	}()
	start := time.Now()
	// Run detached from the request context so that a client disconnect does
	// not abort the vacuum half way through:
	if _, err := conn.Exec(context.WithoutCancel(ctx), `vacuum (full, analyze)`); err != nil {
		return nil, fmt.Errorf("optimize database: %w (the database may be busy, try again later)", err)
	}
	duration := time.Since(start)
	sizeAfter, err := dbSize(ctx)
	if err != nil {
		return nil, err
	}
	return &gen.OptimizeDatabaseResult{
		SizeBefore:      sizeBefore,
		SizeAfter:       sizeAfter,
		DurationSeconds: duration.Seconds(),
	}, nil
}
