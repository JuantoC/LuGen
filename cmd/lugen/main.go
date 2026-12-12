package main

import (
	"context"
	"os"

	"github.com/JuantoC/LuGen/internal/cli"
	"github.com/JuantoC/LuGen/internal/core/config"
	"github.com/JuantoC/LuGen/internal/core/profiles"
)

func main() {
	cfg, err := config.Load(os.Getenv)
	os.Exit(cli.Run(context.Background(), os.Args[1:], cli.Deps{Config: cfg, ConfigErr: err, Profiles: profiles.Channels(), Stdout: os.Stdout, Stderr: os.Stderr}))
}
