//go:build !(js && wasm)

package main

import (
	"context"
	"fmt"
	"os"
)

// main runs the browser demo in a terminal, to compare it with `countermark demo`.
func main() {
	if _, err := Demo(context.Background(), os.Stdout, Options{Width: 80}); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
