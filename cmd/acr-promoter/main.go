// Command acr-promoter promotes container images from a source registry to a
// destination registry, typically across Microsoft Entra tenants.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/walkerrandolphsmith/acr-promoter/internal/app"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := app.Run(ctx, app.Options{
		Args:   os.Args[1:],
		Getenv: os.Getenv,
		Stdout: os.Stdout,
		Stderr: os.Stderr,
	})
	stop()
	os.Exit(code)
}
