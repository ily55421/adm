//go:build !windows

package main

import (
	"context"
	"net"
	"time"
)

func dialAgentPipe(ctx context.Context) (net.Conn, error) {
	pipe, err := defaultPipePath()
	if err != nil {
		return nil, err
	}
	return (&net.Dialer{}).DialContext(ctx, "unix", pipe)
}

func lookupWindowsSID(_ string) (string, error) {
	return "", nil
}

func pipeProbeTimeout() time.Duration { return 500 * time.Millisecond }
