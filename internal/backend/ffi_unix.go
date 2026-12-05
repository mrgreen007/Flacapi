//go:build !windows

package backend

/*
#cgo linux LDFLAGS: -ldl
#cgo darwin LDFLAGS: -ldl

#include <dlfcn.h>
#include <stdint.h>
#include <stdlib.h>

typedef void (*mornye_cb_t)(uint64_t id, int32_t kind, const uint8_t *data, size_t len);
typedef void (*mornye_init_fn)(mornye_cb_t cb, const uint8_t *config_json, size_t len);
typedef void (*mornye_call_fn)(uint64_t id, const char *method, const uint8_t *args_json, size_t args_len, const uint8_t *bytes_ptr, size_t bytes_len);
typedef void (*mornye_cancel_fn)(uint64_t id);
typedef void (*mornye_subscribe_fn)(int32_t kind);
typedef void (*mornye_unsubscribe_fn)(int32_t kind);
typedef void (*mornye_free_fn)(uint8_t *data, size_t len);

extern void goMornyeCallback(uint64_t id, int32_t kind, uint8_t *data, size_t len);

static void *mornye_handle = NULL;
static mornye_init_fn fn_init = NULL;
static mornye_call_fn fn_call = NULL;
static mornye_cancel_fn fn_cancel = NULL;
static mornye_subscribe_fn fn_subscribe = NULL;
static mornye_unsubscribe_fn fn_unsubscribe = NULL;
static mornye_free_fn fn_free = NULL;

static void c_mornye_callback(uint64_t id, int32_t kind, const uint8_t *data, size_t len) {
	goMornyeCallback(id, kind, (uint8_t *)data, len);
}

static const char *mornye_load_library(const char *path) {
	if (mornye_handle != NULL) {
		return NULL;
	}
	void *h = dlopen(path, RTLD_NOW | RTLD_LOCAL);
	if (h == NULL) {
		return dlerror();
	}
	fn_init = (mornye_init_fn)dlsym(h, "mornye_init");
	fn_call = (mornye_call_fn)dlsym(h, "mornye_call");
	fn_cancel = (mornye_cancel_fn)dlsym(h, "mornye_cancel");
	fn_subscribe = (mornye_subscribe_fn)dlsym(h, "mornye_subscribe");
	fn_unsubscribe = (mornye_unsubscribe_fn)dlsym(h, "mornye_unsubscribe");
	fn_free = (mornye_free_fn)dlsym(h, "mornye_free");
	if (!fn_init || !fn_call || !fn_cancel || !fn_subscribe || !fn_unsubscribe || !fn_free) {
		dlclose(h);
		return "missing required mornye_desktop symbols";
	}
	mornye_handle = h;
	return NULL;
}

static void c_mornye_init(const uint8_t *cfg, size_t len) {
	fn_init(c_mornye_callback, cfg, len);
}

static void c_mornye_call(uint64_t id, const char *method, const uint8_t *args, size_t args_len, const uint8_t *bin, size_t bin_len) {
	fn_call(id, method, args, args_len, bin, bin_len);
}

static void c_mornye_cancel(uint64_t id) {
	fn_cancel(id);
}

static void c_mornye_subscribe(int32_t kind) {
	fn_subscribe(kind);
}

static void c_mornye_unsubscribe(int32_t kind) {
	fn_unsubscribe(kind);
}

static void c_mornye_free(uint8_t *data, size_t len) {
	if (data != NULL && fn_free != NULL) {
		fn_free(data, len);
	}
}
*/
import "C"

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"unsafe"
)

var (
	libMu     sync.Mutex
	libLoaded bool
)

//export goMornyeCallback
func goMornyeCallback(id C.uint64_t, kind C.int32_t, data *C.uint8_t, length C.size_t) {
	var copied []byte
	if data != nil && length > 0 {
		copied = C.GoBytes(unsafe.Pointer(data), C.int(length))
	}
	if data != nil {
		C.c_mornye_free(data, length)
	}
	dispatchCallback(uint64(id), int32(kind), copied)
}

func sharedLibName() string {
	if runtime.GOOS == "darwin" {
		return "libmornye_desktop.dylib"
	}
	return "libmornye_desktop.so"
}

func findLibraryPaths() []string {
	name := sharedLibName()
	var candidates []string
	if custom := os.Getenv("FLACAPI_MORNYE_LIB"); custom != "" {
		candidates = append(candidates, custom)
	}
	if exe, err := os.Executable(); err == nil {
		exeDir := filepath.Dir(exe)
		candidates = append(candidates,
			filepath.Join(exeDir, name),
			filepath.Join(exeDir, "lib", name),
		)
	}
	candidates = append(candidates,
		filepath.Join("/usr/local/lib", name),
		filepath.Join("internal", "rust_backend", "target", "release", name),
		filepath.Join("..", "..", "internal", "rust_backend", "target", "release", name),
		name,
	)
	return candidates
}

func ensureNativeLibrary() error {
	libMu.Lock()
	defer libMu.Unlock()
	if libLoaded {
		return nil
	}

	name := sharedLibName()
	var lastErr string
	for _, candidate := range findLibraryPaths() {
		if candidate != name {
			if _, statErr := os.Stat(candidate); statErr != nil {
				continue
			}
			if abs, absErr := filepath.Abs(candidate); absErr == nil {
				candidate = abs
			}
		}
		cPath := C.CString(candidate)
		errPtr := C.mornye_load_library(cPath)
		C.free(unsafe.Pointer(cPath))
		if errPtr == nil {
			libLoaded = true
			return nil
		}
		lastErr = C.GoString(errPtr)
	}
	return fmt.Errorf("failed to load %s: %s", name, lastErr)
}

func nativeInit(configJSON []byte) error {
	if err := ensureNativeLibrary(); err != nil {
		return err
	}
	var ptr *C.uint8_t
	if len(configJSON) > 0 {
		ptr = (*C.uint8_t)(unsafe.Pointer(&configJSON[0]))
	}
	C.c_mornye_init(ptr, C.size_t(len(configJSON)))
	return nil
}

func nativeCall(id uint64, method string, argsJSON, binary []byte) error {
	if err := ensureNativeLibrary(); err != nil {
		return err
	}
	cMethod := C.CString(method)
	defer C.free(unsafe.Pointer(cMethod))

	var argsPtr *C.uint8_t
	if len(argsJSON) > 0 {
		argsPtr = (*C.uint8_t)(unsafe.Pointer(&argsJSON[0]))
	}
	var binPtr *C.uint8_t
	if len(binary) > 0 {
		binPtr = (*C.uint8_t)(unsafe.Pointer(&binary[0]))
	}
	C.c_mornye_call(
		C.uint64_t(id),
		cMethod,
		argsPtr,
		C.size_t(len(argsJSON)),
		binPtr,
		C.size_t(len(binary)),
	)
	return nil
}

func nativeCancel(id uint64) error {
	if err := ensureNativeLibrary(); err != nil {
		return err
	}
	C.c_mornye_cancel(C.uint64_t(id))
	return nil
}

func nativeSubscribe(kind int32) error {
	if err := ensureNativeLibrary(); err != nil {
		return err
	}
	C.c_mornye_subscribe(C.int32_t(kind))
	return nil
}

func nativeUnsubscribe(kind int32) error {
	if err := ensureNativeLibrary(); err != nil {
		return err
	}
	C.c_mornye_unsubscribe(C.int32_t(kind))
	return nil
}
