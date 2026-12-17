package main

import (
	"context"
	"errors"
	"io"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

func TestBrowserCollectorCancellationNeverBecomesEOF(t *testing.T) {
	for i := 0; i < 100; i++ {
		ctx, cancel := context.WithCancel(context.Background())
		p := &controlTestProvider{stream: func(context.Context, provider.Request) (<-chan provider.Chunk, error) {
			ch := make(chan provider.Chunk)
			cancel()
			close(ch)
			return ch, nil
		}}
		if _, _, err := collectBrowserResponse(ctx, p, nil, nil); !errors.Is(err, context.Canceled) || errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatal("cancel/closed race lost cause", err)
		}
	}
}

func TestBrowserCollectorPartialVerdictCannotConfirm(t *testing.T) {
	for _, body := range []string{`{"satisfied":true,"reason":"synthetic fresh evidence"}`, `{"satisfied":true`} {
		p := &controlTestProvider{stream: func(context.Context, provider.Request) (<-chan provider.Chunk, error) {
			ch := make(chan provider.Chunk, 1)
			ch <- provider.Chunk{Type: provider.ChunkText, Text: body}
			close(ch)
			return ch, nil
		}}
		if _, _, err := collectBrowserResponse(context.Background(), p, nil, nil); !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatal("unterminated positive verdict accepted", err)
		}
	}
}
