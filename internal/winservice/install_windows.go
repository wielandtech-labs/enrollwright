// SPDX-License-Identifier: AGPL-3.0-or-later

package winservice

import (
	"errors"
	"fmt"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/eventlog"
	"golang.org/x/sys/windows/svc/mgr"
)

// OwnAccount is an account that Windows makes for this service alone. It has no
// password and is not an administrator.
const OwnAccount = `NT SERVICE\` + Name

const (
	// stopTime is how long the current change gets when the service or the server
	// stops. Without it, Windows allows a few seconds at a shutdown.
	stopTime  = 5 * time.Minute
	startTime = time.Minute
	poll      = 200 * time.Millisecond
)

// Install describes the service to install.
type Install struct {
	Program string // full path
	Args    []string
	Account string // OwnAccount, or a managed service account such as DOMAIN\name$
	// Prepare gives the account its access. If it fails, the service is removed
	// again. The account exists only once the service does.
	Prepare func() error
}

// Do installs the service. It starts with Windows, but not now.
func (in Install) Do() (err error) {
	m, err := connect()
	if err != nil {
		return err
	}
	defer func() { _ = m.Disconnect() }()
	s, err := m.CreateService(Name, in.Program, mgr.Config{
		DisplayName:      Name,
		Description:      "Keeps student accounts in step with the student information system.",
		StartType:        mgr.StartAutomatic,
		DelayedAutoStart: true, // the network and the directory come first
		ErrorControl:     mgr.ErrorNormal,
		ServiceStartName: in.Account,
	}, in.Args...)
	switch {
	case errors.Is(err, windows.ERROR_SERVICE_EXISTS):
		return errors.New(`the service is installed already. To change it, run "enrollwright service remove" first; that keeps all data`)
	case errors.Is(err, windows.ERROR_INVALID_SERVICE_ACCOUNT):
		return fmt.Errorf("windows does not know the account %s, or it can't run services on this server: %w", in.Account, err)
	case err != nil:
		return fmt.Errorf("install the service: %w", err)
	}
	defer func() { err = errors.Join(err, s.Close()) }()
	defer func() {
		if err != nil {
			err = errors.Join(err, s.Delete())
			_ = eventlog.Remove(Name) // it may not be there yet
		}
	}()
	if err := s.SetRecoveryActions([]mgr.RecoveryAction{
		{Type: mgr.ServiceRestart, Delay: time.Minute},
		{Type: mgr.ServiceRestart, Delay: 5 * time.Minute},
		{Type: mgr.ServiceRestart, Delay: 15 * time.Minute},
	}, uint32((24 * time.Hour).Seconds())); err != nil {
		return fmt.Errorf("make the service restart after a crash: %w", err)
	}
	if err := s.SetRecoveryActionsOnNonCrashFailures(true); err != nil {
		return fmt.Errorf("make the service restart after an error: %w", err)
	}
	timeout := uint32(stopTime.Milliseconds()) // a SERVICE_PRESHUTDOWN_INFO
	if err := windows.ChangeServiceConfig2(s.Handle, windows.SERVICE_CONFIG_PRESHUTDOWN_INFO, (*byte)(unsafe.Pointer(&timeout))); err != nil {
		return fmt.Errorf("give the service time to finish at a shutdown: %w", err)
	}
	// A log that is left from before is as good.
	_ = eventlog.Remove(Name)
	if err := eventlog.InstallAsEventCreate(Name, eventlog.Info|eventlog.Warning|eventlog.Error); err != nil {
		return fmt.Errorf("add the service to the event log: %w", err)
	}
	return in.Prepare()
}

// Start starts the service and waits until it runs.
func Start() error {
	return with(func(s *mgr.Service) error {
		if err := s.Start(); err != nil && !errors.Is(err, windows.ERROR_SERVICE_ALREADY_RUNNING) {
			return fmt.Errorf("start the service: %w", err)
		}
		status, err := wait(s, startTime, svc.Running, svc.Stopped)
		if err != nil {
			return err
		}
		if status.State != svc.Running {
			return fmt.Errorf("the service stopped again at once. The Windows event log says why, under Application, from the source %s", Name)
		}
		return nil
	})
}

// Stop stops the service after the change that it is making.
func Stop() error { return with(stop) }

// Remove stops the service and removes it. It deletes no file.
func Remove() error {
	return with(func(s *mgr.Service) error {
		if err := stop(s); err != nil {
			return err
		}
		if err := s.Delete(); err != nil {
			return fmt.Errorf("remove the service: %w", err)
		}
		if err := eventlog.Remove(Name); err != nil && !errors.Is(err, windows.ERROR_FILE_NOT_FOUND) {
			return fmt.Errorf("the service is removed, but not its entry for the event log: %w", err)
		}
		return nil
	})
}

func stop(s *mgr.Service) error {
	if _, err := s.Control(svc.Stop); errors.Is(err, windows.ERROR_SERVICE_NOT_ACTIVE) {
		return nil
	} else if err != nil && !errors.Is(err, windows.ERROR_SERVICE_CANNOT_ACCEPT_CTRL) { // stopping already
		return fmt.Errorf("stop the service: %w", err)
	}
	_, err := wait(s, stopTime, svc.Stopped)
	return err
}

func wait(s *mgr.Service, limit time.Duration, states ...svc.State) (svc.Status, error) {
	for deadline := time.Now().Add(limit); ; time.Sleep(poll) {
		status, err := s.Query()
		if err != nil {
			return status, fmt.Errorf("ask for the state of the service: %w", err)
		}
		for _, state := range states {
			if status.State == state {
				return status, nil
			}
		}
		if time.Now().After(deadline) {
			return status, fmt.Errorf("the service is still not done after %s. It goes on in the background", limit)
		}
	}
}

func connect() (*mgr.Mgr, error) {
	m, err := mgr.Connect()
	if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		return nil, errors.New("only an administrator can do this. Open the terminal with \"Run as administrator\"")
	}
	if err != nil {
		return nil, fmt.Errorf("connect to the Windows service manager: %w", err)
	}
	return m, nil
}

func with(do func(*mgr.Service) error) (err error) {
	m, err := connect()
	if err != nil {
		return err
	}
	defer func() { _ = m.Disconnect() }()
	s, err := m.OpenService(Name)
	if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
		return errors.New(`the service is not installed. Run "enrollwright service install" first`)
	}
	if err != nil {
		return fmt.Errorf("open the service: %w", err)
	}
	defer func() { err = errors.Join(err, s.Close()) }()
	return do(s)
}

// GrantModify lets an account read, write and delete everything in a folder.
func GrantModify(folder, account string) error {
	fail := func(err error) error { return fmt.Errorf("give %s access to %s: %w", account, folder, err) }
	sid, _, _, err := windows.LookupSID("", account)
	if err != nil {
		return fail(err)
	}
	descriptor, err := windows.GetNamedSecurityInfo(folder, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return fail(err)
	}
	old, _, err := descriptor.DACL()
	if err != nil {
		return fail(err)
	}
	const modify = windows.FILE_GENERIC_READ | windows.FILE_GENERIC_WRITE | windows.FILE_GENERIC_EXECUTE | windows.DELETE
	dacl, err := windows.ACLFromEntries([]windows.EXPLICIT_ACCESS{{
		AccessPermissions: modify,
		AccessMode:        windows.GRANT_ACCESS,
		Inheritance:       windows.SUB_CONTAINERS_AND_OBJECTS_INHERIT,
		Trustee: windows.TRUSTEE{
			TrusteeForm:  windows.TRUSTEE_IS_SID,
			TrusteeType:  windows.TRUSTEE_IS_UNKNOWN,
			TrusteeValue: windows.TrusteeValueFromSID(sid),
		},
	}}, old)
	if err != nil {
		return fail(err)
	}
	// Without this, the folder could start taking permissions from its parent.
	control, _, err := descriptor.Control()
	if err != nil {
		return fail(err)
	}
	info := windows.SECURITY_INFORMATION(windows.DACL_SECURITY_INFORMATION)
	if control&windows.SE_DACL_PROTECTED != 0 {
		info |= windows.PROTECTED_DACL_SECURITY_INFORMATION
	}
	if err := windows.SetNamedSecurityInfo(folder, windows.SE_FILE_OBJECT, info, nil, nil, dacl, nil); err != nil {
		return fail(err)
	}
	return nil
}
