//go:build !linux && !darwin

package bridge

import (
	"errors"
	"net"
	"runtime"
	"time"
)

func tcpRTT(conn *net.TCPConn) (time.Duration, error) {
	return 0, errors.New("tcp rtt measurement is not supported on " + runtime.GOOS)
}
