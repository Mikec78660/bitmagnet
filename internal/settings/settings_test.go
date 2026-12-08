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
	return New(Params{
		Load: func(ctx context.Context) ([]string, error) {
			if loadErr != nil {
				return nil, loadErr
			}
			return value, nil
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

func TestAllowsContentTypeEmptyAllowsAll(t *testing.T) {
	m := newTestManager(t, []string{}, nil)
	assert.True(t, m.AllowsContentType(model.NewNullContentType(model.ContentTypeMovie)))
	assert.True(t, m.AllowsContentType(model.NullContentType{}))
}

func TestAllowsContentTypeFilter(t *testing.T) {
	m := newTestManager(t, []string{"movie", "tv_show"}, nil)
	assert.True(t, m.AllowsContentType(model.NewNullContentType(model.ContentTypeMovie)))
	assert.True(t, m.AllowsContentType(model.NewNullContentType(model.ContentTypeTvShow)))
	assert.False(t, m.AllowsContentType(model.NewNullContentType(model.ContentTypeMusic)))
	// unclassified torrents map to "unknown" and are rejected unless explicitly allowed:
	assert.False(t, m.AllowsContentType(model.NullContentType{}))
}

func TestAllowsContentTypeUnknown(t *testing.T) {
	m := newTestManager(t, []string{"movie", "unknown"}, nil)
	assert.True(t, m.AllowsContentType(model.NullContentType{}))
	assert.False(t, m.AllowsContentType(model.NewNullContentType(model.ContentTypeEbook)))
}

func TestAllowsContentTypeFailsOpen(t *testing.T) {
	m := newTestManager(t, nil, errors.New("db down"))
	assert.True(t, m.AllowsContentType(model.NewNullContentType(model.ContentTypeXxx)))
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
