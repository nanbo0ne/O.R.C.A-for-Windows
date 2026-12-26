package boot

import (
	"context"
	"errors"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

var ErrModelNotConnected = errors.New("connect a model first")

// A disconnected tab can load, switch, search and export old conversations.
// No synthetic request or history is ever sent to a fallback provider.
type disconnectedProvider string

func (p disconnectedProvider) Name() string { return string(p) }

func (disconnectedProvider) BeginTask(context.Context, string, string) (context.Context, func(), error) {
	return nil, nil, ErrModelNotConnected
}

func (disconnectedProvider) Stream(context.Context, provider.Request) (<-chan provider.Chunk, error) {
	return nil, ErrModelNotConnected
}
