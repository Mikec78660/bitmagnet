package gqlmodel

import (
	"context"

	"github.com/bitmagnet-io/bitmagnet/internal/settings"
)

type SettingsQuery struct {
	SettingsManager settings.Manager
}

func (q SettingsQuery) CollectContentTypes(ctx context.Context) ([]string, error) {
	return q.SettingsManager.CollectContentTypes(ctx)
}

type SettingsMutation struct {
	SettingsManager settings.Manager
}

func (m SettingsMutation) SetCollectContentTypes(ctx context.Context, contentTypes []string) (*string, error) {
	return nil, m.SettingsManager.SetCollectContentTypes(ctx, contentTypes)
}
