package alertmanager

import (
	"errors"
	"time"

	"obs-transform/internal/pkg/processor"
	"obs-transform/pkg/api"
)

const lookupTimeout = 500 * time.Millisecond

// Backend owns the shared Alertmanager client and connection pool.
type Backend struct {
	client *SilenceClient
}

func NewBackend(config api.AlertmanagerConfig) (*Backend, error) {
	if err := config.Valid(); err != nil {
		return nil, err
	}
	client, err := NewSilenceClient(config.Upstream, lookupTimeout)
	if err != nil {
		return nil, err
	}
	return &Backend{client: client}, nil
}

func (b *Backend) NewProcessor(policy *api.BackendPolicy) (*Processor, error) {
	if policy == nil {
		return nil, errors.New("alertmanager policy is required")
	}
	policies, err := processor.CompilePolicies(policy)
	if err != nil {
		return nil, err
	}
	return &Processor{prefixes: append([]string(nil), policy.PathPrefixes...), policies: policies, client: b.client}, nil
}

func (b *Backend) Close() { b.client.CloseIdleConnections() }
