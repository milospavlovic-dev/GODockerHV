// Command qmpwatch is a throwaway diagnostic tool: connect to a running
// VM's QMP unix socket and print every event as it arrives. Its purpose is
// to observe real guest-reset behavior (the RESET event's guest:true/false
// field, and whether OVMF firmware init ever fires a false-positive reset
// on a normal cold boot) during real usage — including a real OS update's
// reboot chain — before any future feature decides to act on QMP events.
//
// Deliberately standalone: no config-file resolution, no integration with
// internal/vm or internal/web, so it can't affect the main dockerhv
// server's behavior or startup path.
package main

import (
	"fmt"
	"os"
	"time"

	"dockerhv/internal/qmp"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintf(os.Stderr, "usage: %s <path-to-qmp.sock>\n", os.Args[0])
		os.Exit(1)
	}
	path := os.Args[1]

	conn, err := qmp.Dial(path)
	if err != nil {
		fmt.Fprintln(os.Stderr, "qmpwatch:", err)
		os.Exit(1)
	}
	defer conn.Close()

	fmt.Printf("connected to %s, watching events (Ctrl-C to stop)...\n", path)
	for {
		ev, err := conn.Next()
		if err != nil {
			fmt.Fprintln(os.Stderr, "qmpwatch: connection closed:", err)
			os.Exit(1)
		}
		fmt.Printf("[%s] %s %s\n", ev.Timestamp.Format(time.RFC3339), ev.Name, string(ev.Data))
	}
}
