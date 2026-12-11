package assistant

import (
	"github.com/nwverse/persona/server/internal/assistant/channelroute"
	"github.com/nwverse/persona/server/internal/channel"
)

// A channel message's route keys come from channelroute; these names keep the root package's callers as they were.
type channelThreadRouting struct{ r channelroute.Routing }

type threadRouteKeys struct {
	primary, alias string
	topic          string
}

func threadRouting(v channel.View, configured channel.ThreadMode) channelThreadRouting {
	return channelThreadRouting{channelroute.For(v, configured)}
}

func (r channelThreadRouting) keys(m channel.Message) threadRouteKeys {
	k := r.r.Keys(m)
	return threadRouteKeys{primary: k.Primary(), alias: k.Alias(), topic: k.Topic()}
}

func channelTopicRouteKey(chatID, topicID string) string {
	return channelroute.TopicKey(chatID, topicID)
}

func channelGroupRouteKey(chatID string) string { return channelroute.GroupKey(chatID) }

func channelDirectRouteKey(chatID string) string { return channelroute.DirectKey(chatID) }
