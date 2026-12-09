package gqlmodel

import (
	"context"

	"github.com/bitmagnet-io/bitmagnet/internal/gql/gqlmodel/gen"
	"github.com/bitmagnet-io/bitmagnet/internal/settings"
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
