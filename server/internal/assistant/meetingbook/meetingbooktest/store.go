// Package meetingbooktest provides test doubles for meetingbook selection and cutover tests.
//
//persona:layer testkit
package meetingbooktest

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
)

// ChannelStore is the in-memory settings/channel store with the legacy writer as its absent selection. The Assistant
// root's legacy-module fixtures embed it so the C5e default candidate does not silently turn those tests into
// candidate-mode tests. An explicit value, including an empty or unknown mode, passes through unchanged.
type ChannelStore struct {
	platformtest.ChannelStore
}

// Setting implements meetingbook.WriterSettingReader while preserving every other ChannelStore setting behavior.
func (s *ChannelStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	found, err := s.ChannelStore.Setting(ctx, key, out)
	if err == nil && !found && key == meetingbook.WriterSettingKey {
		if setting, ok := out.(*meetingbook.WriterSetting); ok {
			setting.Mode = meetingbook.WriterLegacy
			return true, nil
		}
	}
	return found, err
}
