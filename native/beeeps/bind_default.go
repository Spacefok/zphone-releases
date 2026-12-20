//go:build !android || !cgo

package main

import (
	"errors"
	"net"
)

func bindNetwork(_ *net.UDPConn, handle uint64) error {
	if handle != 0 {
		return errors.New("network selection requires the Android NDK")
	}
	return nil
}
