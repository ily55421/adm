//go:build windows

package main

import (
	"context"
	"net"
	"time"

	"github.com/Microsoft/go-winio"
)

func dialAgentPipe(ctx context.Context) (net.Conn, error) {
	pipe, err := defaultPipePath()
	if err != nil {
		return nil, err
	}
	return winio.DialPipeContext(ctx, pipe)
}

func pipeProbeTimeout() time.Duration { return 500 * time.Millisecond }
