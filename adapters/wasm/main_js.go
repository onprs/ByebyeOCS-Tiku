//go:build js && wasm

package main

import (
	"syscall/js"
)

func main() {
	disp, err := newComputeDispatcher()
	if err != nil {
		panic(err)
	}
	js.Global().Set("tikuInvoke", js.FuncOf(func(_ js.Value, args []js.Value) any {
		if len(args) == 0 {
			return string(invokeCompute(disp, nil))
		}
		return string(invokeCompute(disp, []byte(args[0].String())))
	}))
	select {}
}
