package main

import (
	"context"
	"os"

	"github.com/JuantoC/LuGen/internal/cli"
	"github.com/JuantoC/LuGen/internal/core/config"
)

func main() {
	cfg, err := config.Load(os.Getenv)
	os.Exit(cli.Run(context.Background(), os.Args[1:], cli.Deps{Config: cfg, ConfigErr: err, Stdout: os.Stdout, Stderr: os.Stderr}))
}
