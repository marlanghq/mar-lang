// Command cmd prints the fingerprint of the server source in the module
// rooted at the current directory (stubsource.Fingerprint). The Makefile
// runs it for `make stubs` and `make build`.
package main

import (
	"fmt"
	"os"

	"mar/internal/stubsource"
)

func main() {
	fp, err := stubsource.Fingerprint(".")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println(fp)
}
