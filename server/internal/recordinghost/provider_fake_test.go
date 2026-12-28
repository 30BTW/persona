package recordinghost

import (
	"context"
	"errors"
)

type bridgeProviderFake struct {
	session   any
	targetRef string
	targetPin string
}

func (p *bridgeProviderFake) HostAudioStore() (any, error) {
	return nil, errors.New("no audio store in test")
}

func (p *bridgeProviderFake) HostSessionPort() any { return p.session }

func (p *bridgeProviderFake) HostTranscriptionTarget(context.Context) (string, string, error) {
	return p.targetRef, p.targetPin, nil
}
