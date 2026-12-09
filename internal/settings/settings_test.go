package settings

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/bitmagnet-io/bitmagnet/internal/model"
	"github.com/stretchr/testify/assert"
)

func newTestManager(t *testing.T, value []string, loadErr error) Manager {
	t.Helper()
	return newTestManagerWithRules(t, value, loadErr, nil, nil)
}

func newTestManagerWithRules(
	t *testing.T,
	value []string,
	loadErr error,
	rules []CollectRule,
	rulesErr error,
) Manager {
	t.Helper()
	return New(Params{
		Load: func(ctx context.Context) ([]string, error) {
			if loadErr != nil {
				return nil, loadErr
			}
			return value, nil
		},
		LoadRules: func(ctx context.Context) ([]CollectRule, error) {
			if rulesErr != nil {
				return nil, rulesErr
			}
			return rules, nil
		},
		CacheTtl: time.Second,
	})
}

func TestNormalizeContentTypes(t *testing.T) {
	value, err := NormalizeContentTypes([]string{"Movie", " tv_show ", "movie", "unknown", "tv_show"})
	assert.NoError(t, err)
	assert.Equal(t, []string{"movie", "tv_show", "unknown"}, value)

	_, err = NormalizeContentTypes([]string{"movie", "bogus"})
	assert.Error(t, err)
}

func TestNormalizeCollectRules(t *testing.T) {
	value, err := NormalizeCollectRules([]CollectRule{
		{
			ContentTypes: []string{"Movie", "movie"},
			Resolutions:  []string{"V1080P", "1080p", "v2160p"},
			Languages:    []string{"EN", "en", "de"},
		},
	})
	assert.NoError(t, err)
	assert.Equal(t, []CollectRule{
		{
			ContentTypes: []string{"movie"},
			Resolutions:  []string{"1080p", "2160p"},
			Languages:    []string{"de", "en"},
		},
	}, value)

	// A rule must constrain at least one attribute:
	_, err = NormalizeCollectRules([]CollectRule{{}})
	assert.Error(t, err)

	_, err = NormalizeCollectRules([]CollectRule{{ContentTypes: []string{"movie"}, Resolutions: []string{"bogus"}}})
	assert.Error(t, err)

	_, err = NormalizeCollectRules([]CollectRule{{ContentTypes: []string{"movie"}, Languages: []string{"klingon"}}})
	assert.Error(t, err)
}

func TestAllowsContentEmptyAllowsAll(t *testing.T) {
	m := newTestManager(t, []string{}, nil)
	assert.True(t, m.AllowsContent(model.NewNullContentType(model.ContentTypeMovie), model.NullVideoResolution{}, nil))
	assert.True(t, m.AllowsContent(model.NullContentType{}, model.NullVideoResolution{}, nil))
}

func TestAllowsContentFilter(t *testing.T) {
	m := newTestManager(t, []string{"movie", "tv_show"}, nil)
	assert.True(t, m.AllowsContent(model.NewNullContentType(model.ContentTypeMovie), model.NullVideoResolution{}, nil))
	assert.True(t, m.AllowsContent(model.NewNullContentType(model.ContentTypeTvShow), model.NullVideoResolution{}, nil))
	assert.False(t, m.AllowsContent(model.NewNullContentType(model.ContentTypeMusic), model.NullVideoResolution{}, nil))
	// unclassified torrents map to "unknown" and are rejected unless explicitly allowed:
	assert.False(t, m.AllowsContent(model.NullContentType{}, model.NullVideoResolution{}, nil))
}

func TestAllowsContentUnknown(t *testing.T) {
	m := newTestManager(t, []string{"movie", "unknown"}, nil)
	assert.True(t, m.AllowsContent(model.NullContentType{}, model.NullVideoResolution{}, nil))
	assert.False(t, m.AllowsContent(model.NewNullContentType(model.ContentTypeEbook), model.NullVideoResolution{}, nil))
}

func TestAllowsContentFailsOpen(t *testing.T) {
	m := newTestManager(t, nil, errors.New("db down"))
	assert.True(t, m.AllowsContent(model.NewNullContentType(model.ContentTypeXxx), model.NullVideoResolution{}, nil))

	rulesManager := newTestManagerWithRules(t, nil, nil, nil, errors.New("db down"))
	assert.True(t, rulesManager.AllowsContent(model.NewNullContentType(model.ContentTypeXxx), model.NullVideoResolution{}, nil))
}

func TestAllowsContentRules(t *testing.T) {
	// Collect movies that are 1080p and English, plus any 2160p content:
	m := newTestManagerWithRules(t, nil, nil, []CollectRule{
		{ContentTypes: []string{"movie"}, Resolutions: []string{"1080p"}, Languages: []string{"en"}},
		{Resolutions: []string{"2160p"}},
	}, nil)

	movie := model.NewNullContentType(model.ContentTypeMovie)
	tvShow := model.NewNullContentType(model.ContentTypeTvShow)
	res1080 := model.NewNullVideoResolution(model.VideoResolutionV1080p)
	res720 := model.NewNullVideoResolution(model.VideoResolutionV720p)
	res2160 := model.NewNullVideoResolution(model.VideoResolutionV2160p)
	langs := func(codes ...string) model.Languages {
		l := make(model.Languages, len(codes))
		for _, c := range codes {
			l[model.Language(c)] = struct{}{}
		}
		return l
	}

	// Matches the first rule:
	assert.True(t, m.AllowsContent(movie, res1080, langs("en")))
	assert.True(t, m.AllowsContent(movie, res1080, langs("de", "en")))
	// Fails the resolution or language constraint of the first rule, and the
	// second rule:
	assert.False(t, m.AllowsContent(movie, res720, langs("en")))
	assert.False(t, m.AllowsContent(movie, res1080, langs("de")))
	assert.False(t, m.AllowsContent(movie, res1080, nil))
	// Content type constraint:
	assert.False(t, m.AllowsContent(tvShow, res1080, langs("en")))
	// Matches the second rule (any content type at 2160p):
	assert.True(t, m.AllowsContent(tvShow, res2160, langs("de")))
	assert.True(t, m.AllowsContent(model.NullContentType{}, res2160, nil))
	// Missing resolution never matches a resolution constraint:
	assert.False(t, m.AllowsContent(movie, model.NullVideoResolution{}, langs("en")))
}

func TestAllowsContentLegacyBridge(t *testing.T) {
	// With no rules stored, the legacy flat content-type list is bridged into
	// a single content-type-only rule:
	m := newTestManagerWithRules(t, []string{"movie"}, nil, nil, nil)
	assert.True(t, m.AllowsContent(model.NewNullContentType(model.ContentTypeMovie), model.NewNullVideoResolution(model.VideoResolutionV720p), nil))
	assert.False(t, m.AllowsContent(model.NewNullContentType(model.ContentTypeMusic), model.NullVideoResolution{}, nil))
}

func TestCollectRulesFallsBackToLegacy(t *testing.T) {
	m := newTestManagerWithRules(t, []string{"movie", "tv_show"}, nil, nil, nil)
	rules, err := m.CollectRules(context.Background())
	assert.NoError(t, err)
	assert.Equal(t, []CollectRule{{ContentTypes: []string{"movie", "tv_show"}}}, rules)
}

func TestCollectContentTypesReturnsCopy(t *testing.T) {
	m := newTestManager(t, []string{"movie"}, nil)
	value, err := m.CollectContentTypes(context.Background())
	assert.NoError(t, err)
	assert.Equal(t, []string{"movie"}, value)
	value[0] = "mutated"
	again, err := m.CollectContentTypes(context.Background())
	assert.NoError(t, err)
	assert.Equal(t, []string{"movie"}, again)
}

func TestCollectContentTypesLoadError(t *testing.T) {
	m := newTestManager(t, nil, errors.New("db down"))
	_, err := m.CollectContentTypes(context.Background())
	assert.Error(t, err)
}
