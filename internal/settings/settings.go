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
	// should be collected. An empty array means "collect everything". Kept as
	// the legacy flat form; superseded by CollectRulesKey when set.
	CollectContentTypesKey = "collect_content_types"
	// CollectRulesKey holds a JSON array of CollectRule objects. When present
	// it takes precedence over CollectContentTypesKey. An empty array means
	// "collect everything".
	CollectRulesKey = "collect_rules"
	// ContentTypeUnknown is the pseudo content type name used for torrents
	// that could not be classified.
	ContentTypeUnknown = "unknown"
)

// CollectRule restricts collection to content matching ALL of its
// constraints; an empty constraint list matches anything. Content is
// collected when it matches at least one rule.
type CollectRule struct {
	// ContentTypes are content type names ("movie", "tv_show", ... plus
	// "unknown"). Canonical form: lower case.
	ContentTypes []string `json:"contentTypes,omitempty"`
	// Resolutions are video resolution labels ("720p", "1080p", ...).
	Resolutions []string `json:"resolutions,omitempty"`
	// Languages are alpha-2 language codes ("en", "de", ...).
	Languages []string `json:"languages,omitempty"`
}

type Manager interface {
	// CollectContentTypes returns the content types that should be collected.
	// An empty slice means that all content types are collected.
	CollectContentTypes(ctx context.Context) ([]string, error)
	// SetCollectContentTypes validates and persists the content types that
	// should be collected. An empty slice means that all content types are
	// collected. This is the legacy flat form; it clears any structured rules.
	SetCollectContentTypes(ctx context.Context, contentTypes []string) error
	// CollectRules returns the configured collection rules. An empty slice
	// means that everything is collected.
	CollectRules(ctx context.Context) ([]CollectRule, error)
	// SetCollectRules validates and persists collection rules, superseding
	// the legacy content-type list. An empty slice means "collect everything".
	SetCollectRules(ctx context.Context, rules []CollectRule) error
	// AllowsContent is a fast, cache-backed check used on the processing hot
	// path. Content is allowed when it matches at least one rule (every
	// non-empty constraint of a rule must match). It fails open (returns
	// true) if the settings cannot be loaded or no rules are configured.
	AllowsContent(contentType model.NullContentType, videoResolution model.NullVideoResolution, languages model.Languages) bool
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
	// LoadRules optionally overrides the source of the collect-rules setting
	// (used in tests). Defaults to a database query.
	LoadRules func(ctx context.Context) ([]CollectRule, error)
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
		collectRules:    &cacheEntry[[]CollectRule]{},
		loadCollectFunc: p.Load,
		loadRulesFunc:   p.LoadRules,
	}
	if m.loadCollectFunc == nil {
		m.loadCollectFunc = m.queryCollectContentTypes
	}
	if m.loadRulesFunc == nil {
		m.loadRulesFunc = m.queryCollectRules
	}
	return m
}

type cacheEntry[T any] struct {
	value    T
	hasValue bool
	loadedAt time.Time
}

type manager struct {
	pool             *pgxpool.Pool
	logger           *zap.SugaredLogger
	cacheTtl         time.Duration
	retryInterval    time.Duration
	loadCollectFunc  func(ctx context.Context) ([]string, error)
	loadRulesFunc    func(ctx context.Context) ([]CollectRule, error)
	mutex            sync.Mutex
	collectContent   *cacheEntry[[]string]
	collectSet       map[string]struct{}
	collectRules     *cacheEntry[[]CollectRule]
	compiledRules    []compiledRule
	lastLoadErr      error
	lastLoadAttempt  time.Time
	lastRulesErr     error
	lastRulesAttempt time.Time
}

type compiledRule struct {
	contentTypes map[string]struct{}
	resolutions  map[string]struct{}
	languages    map[string]struct{}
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
	// The flat selection supersedes any structured rules:
	if _, delErr := m.pool.Exec(ctx, `delete from settings where key = $1`, CollectRulesKey); delErr != nil {
		return delErr
	}
	m.mutex.Lock()
	defer m.mutex.Unlock()
	m.applyCollectContentTypes(normalized)
	// Keep the rules view consistent with the flat selection immediately
	// (mirrors the load-time bridge) instead of waiting for the cache to age:
	if len(normalized) > 0 {
		m.applyCollectRules([]CollectRule{{ContentTypes: normalized}})
	} else {
		m.applyCollectRules(nil)
	}
	return nil
}

func (m *manager) AllowsContent(
	contentType model.NullContentType,
	videoResolution model.NullVideoResolution,
	languages model.Languages,
) bool {
	m.mutex.Lock()
	rules, err := m.loadCollectRules(context.Background())
	compiled := m.compiledRules
	m.mutex.Unlock()

	if err != nil || len(rules) == 0 {
		// Fail open: a settings store problem must not stop collection, and no
		// rules means "collect everything".
		return true
	}

	ctKey := ContentTypeUnknown
	if contentType.Valid {
		ctKey = contentType.ContentType.String()
	}
	resKey := ""
	if videoResolution.Valid {
		resKey = videoResolution.VideoResolution.Label()
	}

	for _, rule := range compiled {
		if len(rule.contentTypes) > 0 {
			if _, ok := rule.contentTypes[ctKey]; !ok {
				continue
			}
		}
		if len(rule.resolutions) > 0 {
			if resKey == "" {
				continue
			}
			if _, ok := rule.resolutions[resKey]; !ok {
				continue
			}
		}
		if len(rule.languages) > 0 {
			matched := false
			for lang := range languages {
				if _, ok := rule.languages[string(lang)]; ok {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
		}
		return true
	}

	return false
}

func (m *manager) CollectRules(ctx context.Context) ([]CollectRule, error) {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	value, err := m.loadCollectRules(ctx)
	if err != nil {
		return nil, err
	}
	result := make([]CollectRule, len(value))
	for i, rule := range value {
		result[i] = cloneCollectRule(rule)
	}
	return result, nil
}

func (m *manager) SetCollectRules(ctx context.Context, rules []CollectRule) error {
	normalized, err := NormalizeCollectRules(rules)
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
		CollectRulesKey,
		raw,
	); dbErr != nil {
		return dbErr
	}
	m.mutex.Lock()
	defer m.mutex.Unlock()
	m.applyCollectRules(normalized)
	return nil
}

func cloneCollectRule(rule CollectRule) CollectRule {
	clone := CollectRule{}
	if rule.ContentTypes != nil {
		clone.ContentTypes = slices.Clone(rule.ContentTypes)
	}
	if rule.Resolutions != nil {
		clone.Resolutions = slices.Clone(rule.Resolutions)
	}
	if rule.Languages != nil {
		clone.Languages = slices.Clone(rule.Languages)
	}
	return clone
}

// loadCollectRules returns the cached rules, refreshing them from the database
// if stale. When no rules are stored the legacy flat content-type list is
// bridged into a single rule. A load failure keeps serving the previously
// cached value if there is one.
func (m *manager) loadCollectRules(ctx context.Context) ([]CollectRule, error) {
	entry := m.collectRules
	now := time.Now()

	if entry.hasValue && now.Sub(entry.loadedAt) < m.cacheTtl {
		return entry.value, nil
	}

	if !entry.hasValue && m.lastRulesErr != nil && now.Sub(m.lastRulesAttempt) < m.retryInterval {
		return nil, m.lastRulesErr
	}

	m.lastRulesAttempt = now

	rules, err := m.loadRulesFunc(ctx)
	if err != nil {
		m.lastRulesErr = err
		if entry.hasValue {
			entry.loadedAt = now
			return entry.value, nil
		}
		if m.logger != nil {
			m.logger.Warnf("could not load setting %s: %s", CollectRulesKey, err)
		}
		return nil, err
	}
	m.lastRulesErr = nil

	if len(rules) == 0 {
		// Bridge the legacy flat content-type selection into a single rule:
		if legacy, legacyErr := m.loadCollectContentTypes(ctx); legacyErr == nil && len(legacy) > 0 {
			rules = []CollectRule{{ContentTypes: legacy}}
		}
	}

	m.applyCollectRules(rules)
	return m.collectRules.value, nil
}

func (m *manager) applyCollectRules(rules []CollectRule) {
	compiled := make([]compiledRule, 0, len(rules))
	for _, rule := range rules {
		compiled = append(compiled, compiledRule{
			contentTypes: toSet(rule.ContentTypes),
			resolutions:  toSet(rule.Resolutions),
			languages:    toSet(rule.Languages),
		})
	}
	value := make([]CollectRule, len(rules))
	for i, rule := range rules {
		value[i] = cloneCollectRule(rule)
	}
	m.compiledRules = compiled
	m.collectRules = &cacheEntry[[]CollectRule]{value: value, hasValue: true, loadedAt: time.Now()}
}

func toSet(values []string) map[string]struct{} {
	if len(values) == 0 {
		return nil
	}
	set := make(map[string]struct{}, len(values))
	for _, v := range values {
		set[v] = struct{}{}
	}
	return set
}

func (m *manager) queryCollectRules(ctx context.Context) ([]CollectRule, error) {
	var raw []byte
	err := m.pool.QueryRow(
		ctx,
		`select value from settings where key = $1`,
		CollectRulesKey,
	).Scan(&raw)

	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	var value []CollectRule
	if jsonErr := json.Unmarshal(raw, &value); jsonErr != nil {
		return nil, fmt.Errorf("could not parse setting %s: %w", CollectRulesKey, jsonErr)
	}

	return NormalizeCollectRules(value)
}

// NormalizeCollectRules validates and normalizes collection rules. Empty
// strings are dropped, values are canonicalized (content types lower case,
// resolutions as labels like "1080p", languages as alpha-2 codes), duplicates
// within a rule are removed and each list is sorted. A rule that constrains
// nothing is rejected.
func NormalizeCollectRules(rules []CollectRule) ([]CollectRule, error) {
	if len(rules) == 0 {
		return nil, nil
	}

	result := make([]CollectRule, 0, len(rules))

	for i, rule := range rules {
		contentTypes, err := NormalizeContentTypes(rule.ContentTypes)
		if err != nil {
			return nil, fmt.Errorf("collect rule %d: %w", i+1, err)
		}
		resolutions, err := normalizeResolutions(rule.Resolutions)
		if err != nil {
			return nil, fmt.Errorf("collect rule %d: %w", i+1, err)
		}
		languages, err := normalizeLanguages(rule.Languages)
		if err != nil {
			return nil, fmt.Errorf("collect rule %d: %w", i+1, err)
		}
		if len(contentTypes)+len(resolutions)+len(languages) == 0 {
			return nil, fmt.Errorf("collect rule %d must constrain at least one attribute", i+1)
		}
		result = append(result, CollectRule{
			ContentTypes: contentTypes,
			Resolutions:  resolutions,
			Languages:    languages,
		})
	}

	return result, nil
}

func normalizeResolutions(resolutions []string) ([]string, error) {
	seen := make(map[string]struct{}, len(resolutions))
	result := make([]string, 0, len(resolutions))

	for _, res := range resolutions {
		name := strings.ToLower(strings.TrimSpace(res))
		if name == "" {
			continue
		}
		name = strings.TrimPrefix(name, "v")
		parsed, parseErr := model.ParseVideoResolution("V" + name)
		if parseErr != nil {
			return nil, fmt.Errorf("invalid video resolution: %s", res)
		}
		label := parsed.Label()
		if _, ok := seen[label]; !ok {
			seen[label] = struct{}{}
			result = append(result, label)
		}
	}

	sort.Strings(result)
	return result, nil
}

func normalizeLanguages(languages []string) ([]string, error) {
	seen := make(map[string]struct{}, len(languages))
	result := make([]string, 0, len(languages))

	for _, lang := range languages {
		code := strings.ToLower(strings.TrimSpace(lang))
		if code == "" {
			continue
		}
		if !model.Language(code).IsValid() {
			return nil, fmt.Errorf("invalid language code: %s", lang)
		}
		if _, ok := seen[code]; !ok {
			seen[code] = struct{}{}
			result = append(result, code)
		}
	}

	sort.Strings(result)
	return result, nil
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
