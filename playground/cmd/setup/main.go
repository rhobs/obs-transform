package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"obs_ext_proc/playground"
)

func main() {
	output := flag.String("output", "playground/generated", "generated configuration directory")
	port := flag.Int("port", 8443, "published HTTPS port")
	seed := flag.Bool("seed", false, "seed alerts into the running playground")
	flag.Parse()
	config, err := playground.NewConfig(*port)
	if err == nil {
		err = run(*output, config, *seed)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	for _, tenant := range config.Tenants {
		fmt.Printf("%s: %s (sign in as %s)\n", tenant.Name, tenant.URL, tenant.Username)
	}
}

func run(output string, config playground.Config, seed bool) error {
	if !seed {
		return playground.Prepare(output, config)
	}
	certificate, err := os.ReadFile(filepath.Join(output, "tls.crt"))
	if err != nil {
		return err
	}
	client, err := playground.NewBrowser(certificate, "")
	if err != nil {
		return err
	}
	defer client.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := playground.Wait(ctx, client, config); err != nil {
		return err
	}
	return playground.Seed(ctx, config, certificate, "")
}
