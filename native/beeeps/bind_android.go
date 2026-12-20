//go:build android && cgo

package main

/*
#cgo LDFLAGS: -landroid
#include <android/multinetwork.h>
*/
import "C"

import (
	"net"
	"syscall"
)

// Bind the QUIC transport only. Do not bind the application process or DNS.
func bindNetwork(socket *net.UDPConn, handle uint64) error {
	if handle == 0 {
		return nil
	}
	raw, err := socket.SyscallConn()
	if err != nil {
		return err
	}
	var bindErr error
	err = raw.Control(func(fd uintptr) {
		if rc, e := C.android_setsocknetwork(C.net_handle_t(handle), C.int(fd)); rc != 0 {
			bindErr = e
			if bindErr == nil {
				bindErr = syscall.EINVAL
			}
		}
	})
	if err != nil {
		return err
	}
	return bindErr
}
