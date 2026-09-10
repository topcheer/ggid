package commands

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
)

// openBrowserOS opens the default browser on the user's OS.
func openBrowserOS(url string) {
	var cmd string
	var args []string

	switch runtime.GOOS {
	case "darwin":
		cmd = "open"
		args = []string{url}
	case "windows":
		cmd = "rundll32"
		args = []string{"url.dll,FileProtocolHandler", url}
	default: // linux, freebsd, etc.
		cmd = "xdg-open"
		args = []string{url}
	}

	// (#481(D) R272) headless systems got neither the URL nor the
	// failure - Start's error was fully discarded. Best-effort launch,
	// but print the URL so the user can open it manually.
	if err := exec.Command(cmd, args...).Start(); err != nil {
		fmt.Fprintf(os.Stderr, "could not open browser (%v); open manually: %s\n", err, url)
	}
}
