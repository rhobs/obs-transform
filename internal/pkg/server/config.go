package server

import (
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"strings"
)

type Config struct {
	APIConfigPath string
	GRPCAddr      string
	HTTPAddr      string
	LogLevel      slog.Level
	OTLPEndpoint  string
}

func ParseFlags(args []string) (Config, error) {
	flags := flag.NewFlagSet("obs-transform", flag.ContinueOnError)
	var config Config
	flags.StringVar(&config.APIConfigPath, "api-config", "", "path to tenant policy YAML; omit for pass-through")
	flags.StringVar(&config.GRPCAddr, "grpc-addr", ":9000", "gRPC external processing listen address")
	flags.StringVar(&config.HTTPAddr, "http-addr", ":8080", "HTTP probes and metrics listen address")
	flags.TextVar(&config.LogLevel, "log-level", slog.LevelInfo, "minimum log level: debug, info, warn, error")
	flags.StringVar(&config.OTLPEndpoint, "otlp-endpoint", "", "OTLP/gRPC endpoint URL; omit to disable tracing")
	if err := flags.Parse(args); err != nil {
		return Config{}, err
	}
	if len(flags.Args()) != 0 {
		return Config{}, fmt.Errorf("unexpected arguments: %s", strings.Join(flags.Args(), " "))
	}
	if err := config.valid(); err != nil {
		return Config{}, err
	}
	return config, nil
}

func (c Config) valid() error {
	if strings.TrimSpace(c.GRPCAddr) == "" || strings.TrimSpace(c.HTTPAddr) == "" {
		return errors.New("listen addresses must not be empty")
	}
	return nil
}
