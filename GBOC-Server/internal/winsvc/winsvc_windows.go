//go:build windows

package winsvc

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	scManagerConnect       = 0x0001
	scManagerCreateService = 0x0002

	serviceQueryStatus       = 0x0004
	serviceStart             = 0x0010
	serviceStop              = 0x0020
	serviceChangeConfig      = 0x0002
	serviceAllAccess         = 0xF01FF
	serviceWin32OwnProcess   = 0x00000010
	serviceAutoStart         = 0x00000002
	serviceErrorNormal       = 0x00000001
	serviceConfigDescription = 1
	serviceConfigFailureActs = 2
	scActionRestart          = 1

	serviceStopped         = 0x00000001
	serviceStartPending    = 0x00000002
	serviceStopPending     = 0x00000003
	serviceRunning         = 0x00000004
	serviceAcceptStop      = 0x00000001
	serviceAcceptShutdown  = 0x00000004
	serviceControlStop     = 0x00000001
	serviceControlInterrog = 0x00000004
	serviceControlShutdown = 0x00000005

	errorServiceDoesNotExist = 1060
)

var (
	advapi32                        = windows.NewLazySystemDLL("advapi32.dll")
	procOpenSCManagerW              = advapi32.NewProc("OpenSCManagerW")
	procCreateServiceW              = advapi32.NewProc("CreateServiceW")
	procOpenServiceW                = advapi32.NewProc("OpenServiceW")
	procCloseServiceHandle          = advapi32.NewProc("CloseServiceHandle")
	procDeleteService               = advapi32.NewProc("DeleteService")
	procStartServiceW               = advapi32.NewProc("StartServiceW")
	procControlService              = advapi32.NewProc("ControlService")
	procQueryServiceStatus          = advapi32.NewProc("QueryServiceStatus")
	procChangeServiceConfig2W       = advapi32.NewProc("ChangeServiceConfig2W")
	procStartServiceCtrlDispatcherW = advapi32.NewProc("StartServiceCtrlDispatcherW")
	procRegisterServiceCtrlHandlerW = advapi32.NewProc("RegisterServiceCtrlHandlerExW")
	procSetServiceStatus            = advapi32.NewProc("SetServiceStatus")
)

type serviceStatus struct {
	ServiceType             uint32
	CurrentState            uint32
	ControlsAccepted        uint32
	Win32ExitCode           uint32
	ServiceSpecificExitCode uint32
	CheckPoint              uint32
	WaitHint                uint32
}

type serviceTableEntry struct {
	ServiceName *uint16
	ServiceProc uintptr
}

type serviceDescription struct {
	Description *uint16
}

type scAction struct {
	Type  uint32
	Delay uint32
}

type serviceFailureActions struct {
	ResetPeriod uint32
	RebootMsg   *uint16
	Command     *uint16
	ActionsCnt  uint32
	Actions     *scAction
}

// Status consulta o estado atual do serviço no SCM do Windows.
func Status(name string) (string, error) {
	scm, _, err := procOpenSCManagerW.Call(0, 0, scManagerConnect)
	if scm == 0 {
		return "UNKNOWN", fmt.Errorf("OpenSCManager: %w", err)
	}
	defer procCloseServiceHandle.Call(scm)

	pName, uerr := windows.UTF16PtrFromString(name)
	if uerr != nil {
		return "UNKNOWN", uerr
	}
	svc, _, oerr := procOpenServiceW.Call(scm, uintptr(unsafe.Pointer(pName)), serviceQueryStatus)
	if svc == 0 {
		var errno syscall.Errno
		if errors.As(oerr, &errno) && errno == errorServiceDoesNotExist {
			return "NOT_INSTALLED", nil
		}
		return "UNKNOWN", oerr
	}
	defer procCloseServiceHandle.Call(svc)

	var st serviceStatus
	r, _, qerr := procQueryServiceStatus.Call(svc, uintptr(unsafe.Pointer(&st)))
	if r == 0 {
		return "UNKNOWN", qerr
	}
	switch st.CurrentState {
	case serviceRunning:
		return "RUNNING", nil
	case serviceStopped:
		return "STOPPED", nil
	case serviceStartPending:
		return "STARTING", nil
	case serviceStopPending:
		return "STOPPING", nil
	default:
		return fmt.Sprintf("STATE_%d", st.CurrentState), nil
	}
}

// Install cria (ou recria, se parado) o serviço nativo no Windows com auto-restart em falhas.
func Install(exePath string, cfg ServiceConfig) error {
	if cfg.Name == "" {
		cfg.Name = "GBOCServerGo"
	}
	if cfg.DisplayName == "" {
		cfg.DisplayName = "GBOC Server (Go)"
	}
	if cfg.Description == "" {
		cfg.Description = "GBOC Server em Go: painel central e conexão com os agentes."
	}
	scm, _, err := procOpenSCManagerW.Call(0, 0, scManagerConnect|scManagerCreateService)
	if scm == 0 {
		return fmt.Errorf("OpenSCManager (execute como Administrador): %w", err)
	}
	defer procCloseServiceHandle.Call(scm)

	binCmd := BuildServiceCommand(exePath, cfg)
	pName, _ := windows.UTF16PtrFromString(cfg.Name)
	pDisp, _ := windows.UTF16PtrFromString(cfg.DisplayName)
	pBin, _ := windows.UTF16PtrFromString(binCmd)

	svc, _, cerr := procCreateServiceW.Call(
		scm,
		uintptr(unsafe.Pointer(pName)),
		uintptr(unsafe.Pointer(pDisp)),
		serviceAllAccess,
		serviceWin32OwnProcess,
		serviceAutoStart,
		serviceErrorNormal,
		uintptr(unsafe.Pointer(pBin)),
		0, 0, 0, 0, 0,
	)
	if svc == 0 {
		return fmt.Errorf("CreateService(%s): %w", cfg.Name, cerr)
	}
	defer procCloseServiceHandle.Call(svc)

	pDesc, _ := windows.UTF16PtrFromString(cfg.Description)
	desc := serviceDescription{Description: pDesc}
	procChangeServiceConfig2W.Call(svc, serviceConfigDescription, uintptr(unsafe.Pointer(&desc)))

	actions := [3]scAction{
		{Type: scActionRestart, Delay: 15_000},
		{Type: scActionRestart, Delay: 30_000},
		{Type: scActionRestart, Delay: 60_000},
	}
	fa := serviceFailureActions{
		ResetPeriod: 86400,
		ActionsCnt:  uint32(len(actions)),
		Actions:     &actions[0],
	}
	procChangeServiceConfig2W.Call(svc, serviceConfigFailureActs, uintptr(unsafe.Pointer(&fa)))
	return nil
}

// Uninstall remove o serviço do SCM (parando-o primeiro se estiver rodando).
func Uninstall(name string) error {
	_ = Stop(name)
	scm, _, err := procOpenSCManagerW.Call(0, 0, scManagerConnect)
	if scm == 0 {
		return fmt.Errorf("OpenSCManager: %w", err)
	}
	defer procCloseServiceHandle.Call(scm)
	pName, _ := windows.UTF16PtrFromString(name)
	svc, _, oerr := procOpenServiceW.Call(scm, uintptr(unsafe.Pointer(pName)), serviceAllAccess)
	if svc == 0 {
		return fmt.Errorf("OpenService(%s): %w", name, oerr)
	}
	defer procCloseServiceHandle.Call(svc)
	r, _, derr := procDeleteService.Call(svc)
	if r == 0 {
		return fmt.Errorf("DeleteService(%s): %w", name, derr)
	}
	return nil
}

// Start solicita início do serviço no SCM.
func Start(name string) error {
	scm, _, err := procOpenSCManagerW.Call(0, 0, scManagerConnect)
	if scm == 0 {
		return fmt.Errorf("OpenSCManager: %w", err)
	}
	defer procCloseServiceHandle.Call(scm)
	pName, _ := windows.UTF16PtrFromString(name)
	svc, _, oerr := procOpenServiceW.Call(scm, uintptr(unsafe.Pointer(pName)), serviceStart|serviceQueryStatus)
	if svc == 0 {
		return fmt.Errorf("OpenService(%s): %w", name, oerr)
	}
	defer procCloseServiceHandle.Call(svc)
	r, _, serr := procStartServiceW.Call(svc, 0, 0)
	if r == 0 {
		return fmt.Errorf("StartService(%s): %w", name, serr)
	}
	return nil
}

// Stop envia SERVICE_CONTROL_STOP e aguarda até 20 s pela parada.
func Stop(name string) error {
	scm, _, err := procOpenSCManagerW.Call(0, 0, scManagerConnect)
	if scm == 0 {
		return fmt.Errorf("OpenSCManager: %w", err)
	}
	defer procCloseServiceHandle.Call(scm)
	pName, _ := windows.UTF16PtrFromString(name)
	svc, _, oerr := procOpenServiceW.Call(scm, uintptr(unsafe.Pointer(pName)), serviceStop|serviceQueryStatus)
	if svc == 0 {
		return fmt.Errorf("OpenService(%s): %w", name, oerr)
	}
	defer procCloseServiceHandle.Call(svc)
	var st serviceStatus
	procControlService.Call(svc, serviceControlStop, uintptr(unsafe.Pointer(&st)))
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		r, _, _ := procQueryServiceStatus.Call(svc, uintptr(unsafe.Pointer(&st)))
		if r != 0 && st.CurrentState == serviceStopped {
			return nil
		}
		time.Sleep(250 * time.Millisecond)
	}
	return nil
}

var (
	activeMu     sync.Mutex
	activeName   string
	activeRunner func(context.Context) error
	activeCancel context.CancelFunc
	activeHandle uintptr
	activeErr    error
)

func setSvcState(state, accepted, exitCode, waitHint uint32) {
	if activeHandle == 0 {
		return
	}
	st := serviceStatus{
		ServiceType:      serviceWin32OwnProcess,
		CurrentState:     state,
		ControlsAccepted: accepted,
		Win32ExitCode:    exitCode,
		WaitHint:         waitHint,
	}
	procSetServiceStatus.Call(activeHandle, uintptr(unsafe.Pointer(&st)))
}

func svcCtrlHandler(control, eventType, eventData, contextPtr uintptr) uintptr {
	switch uint32(control) {
	case serviceControlStop, serviceControlShutdown:
		setSvcState(serviceStopPending, 0, 0, 15_000)
		if activeCancel != nil {
			activeCancel()
		}
		return 0
	case serviceControlInterrog:
		return 0
	}
	return 120 // ERROR_CALL_NOT_IMPLEMENTED
}

func svcMain(argc uintptr, argv uintptr) uintptr {
	pName, _ := windows.UTF16PtrFromString(activeName)
	cb := syscall.NewCallback(svcCtrlHandler)
	h, _, _ := procRegisterServiceCtrlHandlerW.Call(uintptr(unsafe.Pointer(pName)), cb, 0)
	if h == 0 {
		return 1
	}
	activeHandle = h
	setSvcState(serviceStartPending, 0, 0, 15_000)
	ctx, cancel := context.WithCancel(context.Background())
	activeCancel = cancel
	setSvcState(serviceRunning, serviceAcceptStop|serviceAcceptShutdown, 0, 0)

	err := activeRunner(ctx)
	activeErr = err
	code := uint32(0)
	if err != nil && !errors.Is(err, context.Canceled) {
		code = 1
	}
	setSvcState(serviceStopped, 0, code, 0)
	return 0
}

// Run conecta o processo ao Service Control Manager do Windows e executa fn(ctx) até receber STOP/SHUTDOWN.
func Run(name string, fn func(ctx context.Context) error) error {
	activeMu.Lock()
	defer activeMu.Unlock()
	if name == "" {
		name = "GBOCServerGo"
	}
	activeName = name
	activeRunner = fn
	activeErr = nil

	pName, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return err
	}
	table := [2]serviceTableEntry{
		{ServiceName: pName, ServiceProc: syscall.NewCallback(svcMain)},
		{ServiceName: nil, ServiceProc: 0},
	}
	r, _, derr := procStartServiceCtrlDispatcherW.Call(uintptr(unsafe.Pointer(&table[0])))
	if r == 0 {
		return fmt.Errorf("StartServiceCtrlDispatcher(%s): %w", name, derr)
	}
	return activeErr
}
