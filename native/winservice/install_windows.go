package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

func installedPath() (string, error) {
	root, err := windows.KnownFolderPath(windows.FOLDERID_ProgramFilesX64, 0)
	if err != nil {
		return "", err
	}
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	expected := filepath.Join(root, installFolder, "resources", "runtime", "zphone-service.exe")
	real, err := filepath.EvalSymlinks(exe)
	if err != nil || !strings.EqualFold(expected, exe) || !strings.EqualFold(expected, real) {
		return "", invalid
	}
	core := filepath.Join(filepath.Dir(expected), "mihomo.exe")
	real, err = filepath.EvalSymlinks(core)
	if err != nil || !strings.EqualFold(core, real) {
		return "", invalid
	}
	return expected, nil
}

func waitFor(s *mgr.Service, state svc.State) error {
	for i := 0; i < 100; i++ {
		status, err := s.Query()
		if err != nil {
			return err
		}
		if status.State == state {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return errors.New("service timeout")
}

func setup(install bool) error {
	exe, err := installedPath()
	if err != nil {
		return err
	}
	manager, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer manager.Disconnect()
	if install {
		s, err := manager.CreateService(serviceName, exe, mgr.Config{
			StartType: mgr.StartAutomatic, ErrorControl: mgr.ErrorNormal,
			DisplayName: displayName, Description: "Manages the Zphone tunnel while the desktop client is connected.",
		})
		if err != nil {
			return err
		}
		defer s.Close()
		if err = s.Start(); err == nil {
			err = waitFor(s, svc.Running)
		}
		if err != nil {
			s.Control(svc.Stop)
			s.Delete()
		}
		return err
	}
	s, err := manager.OpenService(serviceName)
	if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
		return nil
	}
	if err != nil {
		return err
	}
	defer s.Close()
	cfg, err := s.Config()
	if err != nil || !strings.EqualFold(cfg.BinaryPathName, windows.EscapeArg(exe)) {
		return invalid
	}
	state, err := s.Query()
	if err != nil {
		return err
	}
	if state.State != svc.Stopped {
		if state.State != svc.StopPending {
			if _, err = s.Control(svc.Stop); err != nil {
				return err
			}
		}
		if err = waitFor(s, svc.Stopped); err != nil {
			return err
		}
	}
	return s.Delete()
}
