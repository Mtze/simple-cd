// Command simple-cd-executor runs one deployment inside a Kubernetes Job: it
// reads the spec from SIMPLECD_SPEC and exits non-zero on failure.
//
// "simple-cd-executor agent" runs the target agent instead, configured from
// the SIMPLECD_AGENT_* settings (internal/agent).
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/Mtze/simple-cd/internal/agent"
	"github.com/Mtze/simple-cd/internal/executor"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	// Kubernetes sends SIGTERM when activeDeadlineSeconds is reached or the agent pod stops.
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()

	if len(os.Args) > 1 {
		if os.Args[1] != "agent" || len(os.Args) > 2 {
			fmt.Fprintln(os.Stderr, "usage: simple-cd-executor [agent]")
			os.Exit(2)
		}
		cfg, err := agent.FromEnv(os.Getenv, version)
		if err != nil {
			fmt.Fprintln(os.Stderr, "simple-cd-executor agent:", err)
			os.Exit(2)
		}
		if err := agent.New(cfg).Run(ctx); err != nil {
			fmt.Fprintln(os.Stderr, "simple-cd-executor agent:", err)
			os.Exit(1)
		}
		return
	}

	var spec executor.Spec
	if err := json.Unmarshal([]byte(os.Getenv("SIMPLECD_SPEC")), &spec); err != nil {
		fmt.Println("==> FAILED: SIMPLECD_SPEC is not a valid spec:", err)
		os.Exit(2)
	}
	if err := executor.Run(ctx, spec, os.Getenv, os.Stdout); err != nil {
		fmt.Println("==> FAILED:", err)
		os.Exit(1)
	}
	fmt.Println("==> Done")
}
