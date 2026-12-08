// Package settings stores user-configurable application settings that can be
// changed at runtime through the web UI, as opposed to the static configuration
// which is resolved at startup from environment variables and config files.
package settings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/bitmagnet-io/bitmagnet/internal/model"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/zap"
)

// Setting keys stored in the settings table.
const (
	// CollectContentTypesKey holds a JSON array of content type names that
	// should be collected. An empty array means "collect everything".
	CollectContentTypesKey = "collect_content_types"
	// ContentTypeUnknown is the pseudo content type name used for torrents
	// that could not be classified.
	ContentTypeUnknown = "unknown"
)

type Manager interface {
	// CollectContentTypes returns the content types that should be collected.
	// An empty slice means that all content types are collected.
	CollectContentTypes(ctx context.Context) ([]string, error)
	// SetCollectContentTypes validates and persists the content types that
	// should be collected. An empty slice means that all content types are
	// collected.
	SetCollectContentTypes(ctx context.Context, contentTypes []string) error
	// AllowsContentType is a fast, cache-backed check used on the processing
	// hot path. It fails open (returns true) if the setting cannot be loaded.
	AllowsContentType(contentType model.NullContentType) bool
}

type Params struct {
	Pool   *pgxpool.Pool
	Logger *zap.SugaredLogger
	// CacheTtl is the maximum age of the cached setting value. Defaults to
	// 30 seconds. Lower it if the manager runs in a separate process from the
	// one writing the setting.
	CacheTtl time.Duration
	// Load optionally overrides the source of the collect-content-types
	// setting (used in tests). Defaults to a database query.
	Load func(ctx context.Context) ([]string, error)
}

func New(p Params) Manager {
	ttl := p.CacheTtl
	if ttl <= 0 {
		ttl = time.Second * 30
	}
	m := &manager{
		pool:            p.Pool,
		logger:          p.Logger,
		cacheTtl:        ttl,
		retryInterval:   time.Second * 5,
		collectContent:  &cacheEntry[[]string]{},
		loadCollectFunc: p.Load,
	}
	if m.loadCollectFunc == nil {
		m.loadCollectFunc = m.queryCollectContentTypes
	}
	return m
}

type cacheEntry[T any] struct {
	value    T
	hasValue bool
	loadedAt time.Time
}

type manager struct {
	pool            *pgxpool.Pool
	logger          *zap.SugaredLogger
	cacheTtl        time.Duration
	retryInterval   time.Duration
	loadCollectFunc func(ctx context.Context) ([]string, error)
	mutex           sync.Mutex
	collectContent  *cacheEntry[[]string]
	collectSet      map[string]struct{}
	lastLoadErr     error
	lastLoadAttempt time.Time
}

func (m *manager) CollectContentTypes(ctx context.Context) ([]string, error) {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	value, err := m.loadCollectContentTypes(ctx)
	if err != nil {
		return nil, err
	}
	return slices.Clone(value), nil
}

func (m *manager) SetCollectContentTypes(ctx context.Context, contentTypes []string) error {
	normalized, err := NormalizeContentTypes(contentTypes)
	if err != nil {
		return err
	}
	raw, jsonErr := json.Marshal(normalized)
	if jsonErr != nil {
		return jsonErr
	}
	if _, dbErr := m.pool.Exec(
		ctx,
		`insert into settings (key, value, updated_at) values ($1, $2, now())
		on conflict (key) do update set value = excluded.value, updated_at = now()`,
		CollectContentTypesKey,
		raw,
	); dbErr != nil {
		return dbErr
	}
	m.mutex.Lock()
	defer m.mutex.Unlock()
	m.applyCollectContentTypes(normalized)
	return nil
}

func (m *manager) AllowsContentType(contentType model.NullContentType) bool {
	m.mutex.Lock()
	value, err := m.loadCollectContentTypes(context.Background())
	set := m.collectSet
	m.mutex.Unlock()

	if err != nil || len(value) == 0 {
		// Fail open: a settings store problem must not stop collection, and an
		// empty list means "collect everything".
		return true
	}

	key := ContentTypeUnknown
	if contentType.Valid {
		key = contentType.ContentType.String()
	}
	_, ok := set[key]
	return ok
}

// loadCollectContentTypes returns the cached value, refreshing it from the
// database if stale. A load failure keeps serving the previously cached value
// if there is one.
func (m *manager) loadCollectContentTypes(ctx context.Context) ([]string, error) {
	entry := m.collectContent
	now := time.Now()

	if entry.hasValue && now.Sub(entry.loadedAt) < m.cacheTtl {
		return entry.value, nil
	}

	if !entry.hasValue && m.lastLoadErr != nil && now.Sub(m.lastLoadAttempt) < m.retryInterval {
		// Back off from a failing store without hammering it:
		return nil, m.lastLoadErr
	}

	m.lastLoadAttempt = now

	value, err := m.loadCollectFunc(ctx)
	if err != nil {
		m.lastLoadErr = err
		if entry.hasValue {
			// Keep serving the stale value rather than fail:
			entry.loadedAt = now
			return entry.value, nil
		}
		if m.logger != nil {
			m.logger.Warnf("could not load setting %s: %s", CollectContentTypesKey, err)
		}
		return nil, err
	}

	m.lastLoadErr = nil
	m.applyCollectContentTypes(value)
	return m.collectContent.value, nil
}

func (m *manager) applyCollectContentTypes(value []string) {
	set := make(map[string]struct{}, len(value))
	for _, ct := range value {
		set[ct] = struct{}{}
	}
	m.collectSet = set
	m.collectContent = &cacheEntry[[]string]{value: value, hasValue: true, loadedAt: time.Now()}
}

func (m *manager) queryCollectContentTypes(ctx context.Context) ([]string, error) {
	var raw []byte
	err := m.pool.QueryRow(
		ctx,
		`select value from settings where key = $1`,
		CollectContentTypesKey,
	).Scan(&raw)

	if errors.Is(err, pgx.ErrNoRows) {
		return []string{}, nil
	}
	if err != nil {
		return nil, err
	}

	var value []string
	if jsonErr := json.Unmarshal(raw, &value); jsonErr != nil {
		return nil, fmt.Errorf("could not parse setting %s: %w", CollectContentTypesKey, jsonErr)
	}

	normalized, normErr := NormalizeContentTypes(value)
	if normErr != nil {
		return nil, normErr
	}
	return normalized, nil
}

// NormalizeContentTypes validates and normalizes a list of content type names.
// Valid values are the known content types plus ContentTypeUnknown. Duplicates
// are removed and the result is sorted.
func NormalizeContentTypes(contentTypes []string) ([]string, error) {
	seen := make(map[string]struct{}, len(contentTypes))
	result := make([]string, 0, len(contentTypes))

	for _, ct := range contentTypes {
		name := strings.ToLower(strings.TrimSpace(ct))
		if name == "" {
			continue
		}
		if name != ContentTypeUnknown {
			if _, parseErr := model.ParseContentType(name); parseErr != nil {
				return nil, fmt.Errorf("invalid content type: %s", ct)
			}
		}
		if _, ok := seen[name]; !ok {
			seen[name] = struct{}{}
			result = append(result, name)
		}
	}

	sort.Strings(result)
	return result, nil
}
