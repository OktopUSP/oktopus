//go:build darwin

package bridge

import (
	"net"
	"time"

	"golang.org/x/sys/unix"
)

func tcpRTT(conn *net.TCPConn) (time.Duration, error) {
	var info *unix.TCPConnectionInfo
	err := controlFd(conn, func(fd int) (err error) {
		info, err = unix.GetsockoptTCPConnectionInfo(fd, unix.IPPROTO_TCP, unix.TCP_CONNECTION_INFO)
		return err
	})
	if err != nil {
		return 0, err
	}
	return time.Duration(info.Srtt) * time.Millisecond, nil
}
