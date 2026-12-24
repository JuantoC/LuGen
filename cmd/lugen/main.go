package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/JuantoC/LuGen/internal/cli"
	"github.com/JuantoC/LuGen/internal/core/config"
	"github.com/JuantoC/LuGen/internal/core/profiles"
)

func main() {
	os.Exit(run())
}

func run() int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// Without this, a second signal would be swallowed until the command returns instead of killing the process.
	context.AfterFunc(ctx, stop)
	cfg, err := config.Load(os.Getenv)
	return cli.Run(ctx, os.Args[1:], cli.Deps{Config: cfg, ConfigErr: err, Profiles: profiles.Channels(), Stdout: os.Stdout, Stderr: os.Stderr})
}
