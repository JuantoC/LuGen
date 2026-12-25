// Command lugentest is lugen with the channel profiles of the directory in LUGEN_TEST_PROFILES, so that a script
// can point their feed at a local server.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/JuantoC/LuGen/internal/cli"
	"github.com/JuantoC/LuGen/internal/core/config"
)

func main() {
	os.Exit(run())
}

func run() int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	context.AfterFunc(ctx, stop)
	cfg, err := config.Load(os.Getenv)
	return cli.Run(ctx, os.Args[1:], cli.Deps{
		Config: cfg, ConfigErr: err, Profiles: os.DirFS(os.Getenv("LUGEN_TEST_PROFILES")), Stdout: os.Stdout, Stderr: os.Stderr,
	})
}
