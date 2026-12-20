package main

import (
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unsafe"

	"github.com/tailscale/go-winio"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

var serviceName = "ZphoneVpn"
var installFolder = "Zphone"
var displayName = "Zphone VPN"
var address = `\\.\pipe\` + serviceName + "-v1"

// Local interactive clients get read/write but not FILE_CREATE_PIPE_INSTANCE.
const clientAccess = 0x12019B
const acl = "D:P(A;;GA;;;SY)(A;;0x12019B;;;IU)"
const systemOnly = "D:P(A;;GA;;;SY)"

func main() {
	if len(os.Args) == 2 && (os.Args[1] == "--install" || os.Args[1] == "--uninstall") {
		if setup(os.Args[1] == "--install") != nil {
			os.Exit(1)
		}
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "--client" {
		if !relay() {
			os.Exit(1)
		}
		return
	}
	if len(os.Args) != 1 {
		os.Exit(2)
	}
	if err := svc.Run(serviceName, service{}); err != nil {
		os.Exit(1)
	}
}

func pipeHandle(c net.Conn) windows.Handle {
	if f, ok := c.(interface{ Fd() uintptr }); ok {
		return windows.Handle(f.Fd())
	}
	return windows.InvalidHandle
}

// Never send profile data to a pipe squatter. Bind the server PID to the SCM.
func authenticServer(c net.Conn) bool {
	var pid uint32
	if windows.GetNamedPipeServerProcessId(pipeHandle(c), &pid) != nil || pid == 0 {
		return false
	}
	manager, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_CONNECT)
	if err != nil {
		return false
	}
	defer windows.CloseServiceHandle(manager)
	name, _ := windows.UTF16PtrFromString(serviceName)
	h, err := windows.OpenService(manager, name, windows.SERVICE_QUERY_STATUS)
	if err != nil {
		return false
	}
	defer windows.CloseServiceHandle(h)
	s, err := (&mgr.Service{Handle: h}).Query()
	return err == nil && s.State == svc.Running && s.ProcessId == pid
}
func relay() bool {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	c, err := winio.DialPipeAccessImpLevel(ctx, address, clientAccess, winio.PipeImpLevelIdentification)
	if err != nil {
		return false
	}
	defer c.Close()
	if !authenticServer(c) {
		return false
	}
	go func() { io.Copy(c, os.Stdin); c.Close() }()
	_, err = io.Copy(os.Stdout, c)
	return err == nil
}

func allowedClient(c net.Conn) bool {
	var pid, session uint32
	if windows.GetNamedPipeClientProcessId(pipeHandle(c), &pid) != nil {
		return false
	}
	proc, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return false
	}
	defer windows.CloseHandle(proc)
	if windows.ProcessIdToSessionId(pid, &session) != nil || session == 0 || session != windows.WTSGetActiveConsoleSessionId() {
		return false
	}
	var active, caller windows.Token
	if windows.WTSQueryUserToken(session, &active) != nil {
		return false
	}
	defer active.Close()
	if windows.OpenProcessToken(proc, windows.TOKEN_QUERY, &caller) != nil {
		return false
	}
	defer caller.Close()
	a, err := active.GetTokenUser()
	if err != nil {
		return false
	}
	b, err := caller.GetTokenUser()
	if err != nil || !a.User.Sid.Equals(b.User.Sid) {
		return false
	}
	var buf [32768]uint16
	size := uint32(len(buf))
	if windows.QueryFullProcessImageName(proc, 0, &buf[0], &size) != nil {
		return false
	}
	exe, err := os.Executable()
	return err == nil && strings.EqualFold(exe, windows.UTF16ToString(buf[:size]))
}

// Keep the job handle open for the entire service lifetime. A crash also
// terminates the child core, even if Electron didn't have time to disconnect.
func ownJob() bool {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return false
	}
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err = windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		return false
	}
	return windows.AssignProcessToJobObject(job, windows.CurrentProcess()) == nil
}

type service struct{}

func (service) Execute(_ []string, requests <-chan svc.ChangeRequest, changes chan<- svc.Status) (bool, uint32) {
	changes <- svc.Status{State: svc.StartPending}
	exe, err := installedPath()
	if err != nil || !ownJob() {
		return false, 1
	}
	ln, err := winio.ListenPipe(address, &winio.PipeConfig{SecurityDescriptor: acl})
	if err != nil {
		return false, 2
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			if allowedClient(c) {
				serve(ctx, c, filepath.Dir(exe))
			}
			c.Close()
		}
	}()
	ready := svc.Status{State: svc.Running, Accepts: svc.AcceptStop | svc.AcceptShutdown}
	changes <- ready
	for {
		select {
		case <-done:
			cancel()
			ln.Close()
			return false, 3
		case cmd := <-requests:
			switch cmd.Cmd {
			case svc.Interrogate:
				changes <- ready
			case svc.Stop, svc.Shutdown:
				changes <- svc.Status{State: svc.StopPending, WaitHint: 5000}
				cancel()
				ln.Close()
				<-done
				return false, 0
			}
		}
	}
}
