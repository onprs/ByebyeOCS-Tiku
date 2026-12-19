//go:build cgo

// Command cabi 导出极简稳定的 C-ABI 原生库入口，支持编译为 iOS c-archive（XCFramework）、
// Android NDK c-shared（.so）与桌面端共享库（.so / .dylib / .dll）。
package main

/*
#include <stdlib.h>
#include <stdint.h>
#include <stddef.h>
*/
import "C"

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"net/http"
	"sync"
	"sync/atomic"
	"unsafe"

	"github.com/onprs/ByebyeOCS-Tiku/bridge"
	"github.com/onprs/ByebyeOCS-Tiku/contract"
)

const (
	tikuOK               = 0
	tikuErrInvalidHandle = -1
	tikuErrInvalidArgs   = -2
	tikuErrOutOfMemory   = -3
	maxCABIInputBytes    = uint64(64 << 20)
)

type runtimeEntry struct {
	disp     *bridge.Dispatcher
	inflight sync.WaitGroup
}

var (
	nextHandle atomic.Uint64
	handlesMu  sync.RWMutex
	handles    = make(map[uint64]*runtimeEntry)
)

func writeCBytes(data []byte, outPtr **C.char, outLen *C.size_t) bool {
	if outPtr == nil {
		return true
	}
	n := len(data)
	buf := C.malloc(C.size_t(n + 1))
	if buf == nil {
		*outPtr = nil
		if outLen != nil {
			*outLen = 0
		}
		return false
	}
	dst := unsafe.Slice((*byte)(buf), n+1)
	copy(dst, data)
	dst[n] = 0
	*outPtr = (*C.char)(buf)
	if outLen != nil {
		*outLen = C.size_t(n)
	}
	return true
}

func readCBytes(ptr *C.char, length C.size_t) ([]byte, bool) {
	uLen := uint64(length)
	if uLen == 0 {
		return nil, true
	}
	if ptr == nil || uLen > maxCABIInputBytes || uLen > math.MaxInt32 {
		return nil, false
	}
	return C.GoBytes(unsafe.Pointer(ptr), C.int(uLen)), true
}

func acquireHandle(handle uint64) *runtimeEntry {
	handlesMu.RLock()
	entry, ok := handles[handle]
	if ok && entry != nil {
		entry.inflight.Add(1)
	}
	handlesMu.RUnlock()
	if !ok {
		return nil
	}
	return entry
}

//export tiku_abi_version
func tiku_abi_version() C.uint32_t {
	return C.uint32_t(contract.ABIVersion)
}

//export tiku_runtime_new
func tiku_runtime_new(configJSON *C.char, configLen C.size_t, errOut **C.char, errLen *C.size_t) C.uint64_t {
	if errOut != nil {
		*errOut = nil
	}
	if errLen != nil {
		*errLen = 0
	}
	rawBytes, ok := readCBytes(configJSON, configLen)
	if !ok {
		errBytes, _ := json.Marshal(contract.NewError(contract.CodeInvalidRequest, "配置参数指针无效或超过大小上限", http.StatusBadRequest, false))
		_ = writeCBytes(errBytes, errOut, errLen)
		return 0
	}
	var cfg contract.RuntimeConfig
	raw := bytes.TrimSpace(rawBytes)
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &cfg); err != nil {
			errBytes, _ := json.Marshal(contract.NewError(contract.CodeInvalidRequest, "RuntimeConfig JSON 格式无效", http.StatusBadRequest, false))
			_ = writeCBytes(errBytes, errOut, errLen)
			return 0
		}
	}
	disp, err := bridge.New(cfg)
	if err != nil {
		errBytes, _ := json.Marshal(contract.AsError(err))
		_ = writeCBytes(errBytes, errOut, errLen)
		return 0
	}
	id := nextHandle.Add(1)
	handlesMu.Lock()
	handles[id] = &runtimeEntry{disp: disp}
	handlesMu.Unlock()
	return C.uint64_t(id)
}

//export tiku_runtime_free
func tiku_runtime_free(handle C.uint64_t) {
	id := uint64(handle)
	if id == 0 {
		return
	}
	handlesMu.Lock()
	entry, ok := handles[id]
	if ok {
		delete(handles, id)
	}
	handlesMu.Unlock()
	if !ok || entry == nil {
		return
	}
	entry.disp.Close()
	entry.inflight.Wait()
}

//export tiku_invoke
func tiku_invoke(handle C.uint64_t, reqJSON *C.char, reqLen C.size_t, respOut **C.char, respLen *C.size_t) C.int32_t {
	if respOut == nil {
		return tikuErrInvalidArgs
	}
	*respOut = nil
	if respLen != nil {
		*respLen = 0
	}
	req, ok := readCBytes(reqJSON, reqLen)
	if !ok {
		return tikuErrInvalidArgs
	}
	entry := acquireHandle(uint64(handle))
	if entry == nil {
		return tikuErrInvalidHandle
	}
	defer entry.inflight.Done()

	resp := entry.disp.Invoke(context.Background(), req)
	if !writeCBytes(resp, respOut, respLen) {
		return tikuErrOutOfMemory
	}
	return tikuOK
}

//export tiku_cancel
func tiku_cancel(handle C.uint64_t, callID *C.char, callIDLen C.size_t) C.int32_t {
	rawID, ok := readCBytes(callID, callIDLen)
	if !ok {
		return tikuErrInvalidArgs
	}
	entry := acquireHandle(uint64(handle))
	if entry == nil {
		return tikuErrInvalidHandle
	}
	defer entry.inflight.Done()

	if entry.disp.Cancel(string(rawID)) {
		return 1
	}
	return 0
}

//export tiku_bytes_free
func tiku_bytes_free(ptr *C.char) {
	if ptr != nil {
		C.free(unsafe.Pointer(ptr))
	}
}

func main() {}
