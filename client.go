package main

import (
	"fmt"
	"sync"

	appie "github.com/gwillem/appie-go"
)

var (
	clientMu     sync.RWMutex
	globalClient *appie.Client
)

// GetClient returns the shared appie client, creating it from the tokens file if
// needed.
func GetClient(tokensPath string) (*appie.Client, error) {
	clientMu.RLock()
	c := globalClient
	clientMu.RUnlock()
	if c != nil {
		return c, nil
	}
	return ReloadClient(tokensPath)
}

// ReloadClient replaces the shared client after a change of the tokens file.
//
// The client gets no expiry time, because appie-go would then refresh the tokens by
// itself, past refreshMu. So call RefreshIfNeeded before using a client.
func ReloadClient(tokensPath string) (*appie.Client, error) {
	tokens, err := LoadTokens(tokensPath)
	if err != nil {
		return nil, fmt.Errorf("create appie client: %w", err)
	}
	opts := []appie.Option{appie.WithBaseURL(ahAPIBase)}
	if tokens != nil {
		opts = append(opts, appie.WithTokens(tokens.AccessToken, tokens.RefreshToken))
	}
	c := appie.New(opts...)
	clientMu.Lock()
	globalClient = c
	clientMu.Unlock()
	return c, nil
}
