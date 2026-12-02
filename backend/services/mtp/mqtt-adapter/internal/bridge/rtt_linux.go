//go:build linux

package bridge

import (
	"net"
	"time"

	"golang.org/x/sys/unix"
)

func tcpRTT(conn *net.TCPConn) (time.Duration, error) {
	var info *unix.TCPInfo
	err := controlFd(conn, func(fd int) (err error) {
		info, err = unix.GetsockoptTCPInfo(fd, unix.IPPROTO_TCP, unix.TCP_INFO)
		return err
	})
	if err != nil {
		return 0, err
	}
	return time.Duration(info.Rtt) * time.Microsecond, nil
}
