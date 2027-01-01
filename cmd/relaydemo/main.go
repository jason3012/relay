// Command relaydemo runs Relay's demo and measurements. "serve" runs inside the
// cluster, sending events and playing the customers' endpoints. "run" runs on
// your computer, breaks things on purpose and writes the report.
package main

import (
	"fmt"
	"os"
)

func main() {
	var err error
	switch {
	case len(os.Args) == 2 && os.Args[1] == "serve":
		err = serve()
	case len(os.Args) >= 2 && os.Args[1] == "run":
		err = run(os.Args[2:])
	default:
		err = fmt.Errorf("usage: relaydemo serve | relaydemo run [demo|throughput|latency|isolation|autoscaling ...]")
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "relaydemo:", err)
		os.Exit(1)
	}
}
