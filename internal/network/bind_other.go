//go:build !linux

package network

import (
	"errors"
	"syscall"
)

func bindControl(iface string) func(network, address string, c syscall.RawConn) error {
	return func(_, _ string, c syscall.RawConn) error {
		return errors.New("interface binding (SO_BINDTODEVICE) is only supported on Linux")
	}
}

func InterfaceBindSupported() bool { return false }
