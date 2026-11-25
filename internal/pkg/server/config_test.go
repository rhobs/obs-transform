package server

import (
	"errors"
	"flag"
	"log/slog"
	"testing"
)

func TestParseFlags(t *testing.T) {
	defaults, err := ParseFlags(nil)
	if err != nil {
		t.Fatal(err)
	}
	if defaults.GRPCAddr != ":9000" || defaults.HTTPAddr != ":8080" || defaults.LogLevel != slog.LevelInfo || defaults.OTLPEndpoint != "" {
		t.Fatalf("default config = %+v", defaults)
	}
	config, err := ParseFlags([]string{"-api-config=policies.yaml", "-grpc-addr=127.0.0.1:9001", "-http-addr=127.0.0.1:8081", "-log-level=debug", "-otlp-endpoint=http://collector:4317"})
	if err != nil {
		t.Fatal(err)
	}
	if config.APIConfigPath != "policies.yaml" || config.GRPCAddr != "127.0.0.1:9001" || config.HTTPAddr != "127.0.0.1:8081" || config.LogLevel != slog.LevelDebug || config.OTLPEndpoint != "http://collector:4317" {
		t.Fatalf("override config = %+v", config)
	}
	if _, err := ParseFlags([]string{"-h"}); !errors.Is(err, flag.ErrHelp) {
		t.Fatalf("help error = %v, want flag.ErrHelp", err)
	}
}

func TestParseFlagsRejectsInvalidArguments(t *testing.T) {
	for _, args := range [][]string{
		{"-grpc-addr="}, {"-http-addr= "}, {"-log-level=verbose"}, {"-unknown"}, {"extra"},
	} {
		if _, err := ParseFlags(args); err == nil {
			t.Errorf("ParseFlags(%v) accepted invalid arguments", args)
		}
	}
}
