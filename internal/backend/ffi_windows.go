//go:build windows

package backend

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

type nativeLib struct {
	dll                *windows.DLL
	procInit           *windows.Proc
	procCall           *windows.Proc
	procCancel         *windows.Proc
	procSubscribe      *windows.Proc
	procUnsubscribe    *windows.Proc
	procFree           *windows.Proc
	callbackPtr        uintptr
}

var (
	libMu sync.Mutex
	lib   *nativeLib
)

func findLibraryPaths() []string {
	var candidates []string
	if custom := os.Getenv("FLACAPI_MORNYE_LIB"); custom != "" {
		candidates = append(candidates, custom)
	}
	if exe, err := os.Executable(); err == nil {
		exeDir := filepath.Dir(exe)
		candidates = append(candidates,
			filepath.Join(exeDir, "mornye_desktop.dll"),
			filepath.Join(exeDir, "lib", "mornye_desktop.dll"),
		)
	}
	candidates = append(candidates,
		filepath.Join("internal", "rust_backend", "target", "release", "mornye_desktop.dll"),
		filepath.Join("..", "..", "internal", "rust_backend", "target", "release", "mornye_desktop.dll"),
		"mornye_desktop.dll",
	)
	return candidates
}

func loadNativeLibrary() (*nativeLib, error) {
	libMu.Lock()
	defer libMu.Unlock()
	if lib != nil {
		return lib, nil
	}

	var loaded *windows.DLL
	var lastErr error
	for _, candidate := range findLibraryPaths() {
		if candidate != "mornye_desktop.dll" {
			if _, statErr := os.Stat(candidate); statErr != nil {
				continue
			}
			if abs, absErr := filepath.Abs(candidate); absErr == nil {
				candidate = abs
			}
		}
		dll, err := windows.LoadDLL(candidate)
		if err == nil {
			loaded = dll
			break
		}
		lastErr = err
	}
	if loaded == nil {
		return nil, fmt.Errorf("failed to load mornye_desktop.dll (build with cargo build --release --locked -p mornye-desktop or set FLACAPI_MORNYE_LIB): %w", lastErr)
	}

	lookup := func(name string) (*windows.Proc, error) {
		proc, err := loaded.FindProc(name)
		if err != nil {
			return nil, fmt.Errorf("missing symbol %s in mornye_desktop.dll: %w", name, err)
		}
		return proc, nil
	}

	pInit, err := lookup("mornye_init")
	if err != nil {
		return nil, err
	}
	pCall, err := lookup("mornye_call")
	if err != nil {
		return nil, err
	}
	pCancel, err := lookup("mornye_cancel")
	if err != nil {
		return nil, err
	}
	pSub, err := lookup("mornye_subscribe")
	if err != nil {
		return nil, err
	}
	pUnsub, err := lookup("mornye_unsubscribe")
	if err != nil {
		return nil, err
	}
	pFree, err := lookup("mornye_free")
	if err != nil {
		return nil, err
	}

	cb := syscall.NewCallback(func(id uintptr, kind uintptr, data unsafe.Pointer, length uintptr) uintptr {
		var copied []byte
		if data != nil && length > 0 {
			copied = make([]byte, int(length))
			copy(copied, unsafe.Slice((*byte)(data), int(length)))
		}
		if data != nil {
			_, _, _ = pFree.Call(uintptr(data), length)
		}
		dispatchCallback(uint64(id), int32(uint32(kind)), copied)
		return 0
	})

	lib = &nativeLib{
		dll:             loaded,
		procInit:        pInit,
		procCall:        pCall,
		procCancel:      pCancel,
		procSubscribe:   pSub,
		procUnsubscribe: pUnsub,
		procFree:        pFree,
		callbackPtr:     cb,
	}
	return lib, nil
}

func nativeInit(configJSON []byte) error {
	l, err := loadNativeLibrary()
	if err != nil {
		return err
	}
	var ptr uintptr
	var length uintptr
	if len(configJSON) > 0 {
		ptr = uintptr(unsafe.Pointer(&configJSON[0]))
		length = uintptr(len(configJSON))
	}
	_, _, _ = l.procInit.Call(l.callbackPtr, ptr, length)
	return nil
}

func nativeCall(id uint64, method string, argsJSON, binary []byte) error {
	l, err := loadNativeLibrary()
	if err != nil {
		return err
	}
	methodBytes := append([]byte(method), 0)
	var argsPtr, argsLen uintptr
	if len(argsJSON) > 0 {
		argsPtr = uintptr(unsafe.Pointer(&argsJSON[0]))
		argsLen = uintptr(len(argsJSON))
	}
	var binPtr, binLen uintptr
	if len(binary) > 0 {
		binPtr = uintptr(unsafe.Pointer(&binary[0]))
		binLen = uintptr(len(binary))
	}
	_, _, _ = l.procCall.Call(
		uintptr(id),
		uintptr(unsafe.Pointer(&methodBytes[0])),
		argsPtr,
		argsLen,
		binPtr,
		binLen,
	)
	return nil
}

func nativeCancel(id uint64) error {
	l, err := loadNativeLibrary()
	if err != nil {
		return err
	}
	_, _, _ = l.procCancel.Call(uintptr(id))
	return nil
}

func nativeSubscribe(kind int32) error {
	l, err := loadNativeLibrary()
	if err != nil {
		return err
	}
	_, _, _ = l.procSubscribe.Call(uintptr(uint32(kind)))
	return nil
}

func nativeUnsubscribe(kind int32) error {
	l, err := loadNativeLibrary()
	if err != nil {
		return err
	}
	_, _, _ = l.procUnsubscribe.Call(uintptr(uint32(kind)))
	return nil
}
