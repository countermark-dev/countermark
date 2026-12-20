// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

//go:build js && wasm

package main

import (
	"context"
	"syscall/js"
	"time"
)

// jsWriter hands each chunk of terminal output to a JavaScript function.
type jsWriter struct{ fn js.Value }

func (w jsWriter) Write(b []byte) (int, error) {
	w.fn.Invoke(string(b))
	return len(b), nil
}

// main sets countermarkDemo(options, write) on the page and waits.
// options: {full, fix, latencyMs, width}. write gets terminal output.
// It returns a promise of {report, score, pass, fail, unclear}.
func main() {
	js.Global().Set("countermarkDemo", js.FuncOf(func(this js.Value, args []js.Value) any {
		opt, write := args[0], args[1]
		o := Options{
			Full:    opt.Get("full").Truthy(),
			Fix:     opt.Get("fix").Truthy(),
			Latency: time.Duration(opt.Get("latencyMs").Int()) * time.Millisecond,
			Width:   opt.Get("width").Int(),
		}
		return js.Global().Get("Promise").New(js.FuncOf(func(this js.Value, pr []js.Value) any {
			resolve, reject := pr[0], pr[1]
			go func() {
				res, err := Demo(context.Background(), jsWriter{write}, o)
				if err != nil {
					reject.Invoke(js.Global().Get("Error").New(err.Error()))
					return
				}
				resolve.Invoke(map[string]any{
					"report": res.Report, "score": res.Score,
					"pass": res.Counts.Pass, "fail": res.Counts.Fail, "unclear": res.Counts.Unclear,
				})
			}()
			return nil
		}))
	}))
	js.Global().Set("countermarkVersion", version)
	select {}
}
