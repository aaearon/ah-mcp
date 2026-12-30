package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aaearon/ah-mcp/internal/atomicfile"
)

// AH hosts; variables so that tests can point them at a fake.
var (
	ahAPIBase   = "https://api.ah.nl"
	ahLoginBase = "https://login.ah.nl"
)

const (
	ahClientID      = "appie-ios"
	ahClientVersion = "9.28"
	ahUserAgent     = "Appie/9.28 (iPhone17,3; iPhone; CPU OS 26_1 like Mac OS X)"
	tokenRefreshBuf = 60 * time.Second
	refreshTimeout  = 30 * time.Second
)

// tokenFile is the on-disk format, the same as that of appie-go.
type tokenFile struct {
	AccessToken  string    `json:"access_token"`
	RefreshToken string    `json:"refresh_token"`
	MemberID     string    `json:"member_id,omitempty"`
	ExpiresAt    time.Time `json:"expires_at,omitempty"`
}

// tokenResponse matches the AH OAuth token API response.
type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	MemberID     string `json:"member_id,omitempty"`
	ExpiresIn    int    `json:"expires_in"`
}

// refreshMu guards every change of the tokens file: a refresh, a login and a logout.
// AH may accept a refresh token only once, and a refresh must not write back a login
// that was replaced or ended in the meantime.
var refreshMu sync.Mutex

// rejectedRefreshToken is the last refresh token that AH refused. It counts as
// logged out. The token stays on disk, in case AH was wrong.
var rejectedRefreshToken atomic.Pointer[string]

// TokensPath returns the path for storing OAuth tokens.
// Override with AH_TOKENS_PATH env var; otherwise uses XDG-compliant location.
func TokensPath() string {
	if p := os.Getenv("AH_TOKENS_PATH"); p != "" {
		return p
	}
	configDir, err := os.UserConfigDir()
	if err != nil {
		configDir = os.TempDir()
	}
	return filepath.Join(configDir, "ah-mcp", "tokens.json")
}

// LoadTokens reads tokens from disk. Returns nil (no error) if file does not exist.
func LoadTokens(path string) (*tokenFile, error) {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read tokens: %w", err)
	}
	var tf tokenFile
	if err := json.Unmarshal(data, &tf); err != nil {
		return nil, fmt.Errorf("parse tokens: %w", err)
	}
	return &tf, nil
}

// SaveTokens replaces the tokens file. The caller holds refreshMu.
func SaveTokens(path string, tf *tokenFile) error {
	data, err := json.MarshalIndent(tf, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal tokens: %w", err)
	}
	if err := atomicfile.Write(path, data); err != nil {
		return fmt.Errorf("write tokens: %w", err)
	}
	return nil
}

// IsAuthenticated returns true if a refresh token is stored on disk that AH has not
// refused.
func IsAuthenticated(path string) bool {
	tf, err := LoadTokens(path)
	if err != nil || tf == nil {
		return false
	}
	rejected := rejectedRefreshToken.Load()
	return tf.RefreshToken != "" && (rejected == nil || *rejected != tf.RefreshToken)
}

// RefreshIfNeeded refreshes the access token if it expires within tokenRefreshBuf.
// Saves updated tokens on success.
func RefreshIfNeeded(ctx context.Context, path string) error {
	refreshMu.Lock()
	defer refreshMu.Unlock()
	tf, err := LoadTokens(path)
	if err != nil {
		return fmt.Errorf("load tokens for refresh: %w", err)
	}
	if tf == nil || tf.RefreshToken == "" {
		return fmt.Errorf("no refresh token available")
	}

	if !tf.ExpiresAt.IsZero() && time.Until(tf.ExpiresAt) > tokenRefreshBuf {
		return nil // still valid
	}

	reqBody := map[string]string{
		"clientId":     ahClientID,
		"refreshToken": tf.RefreshToken,
	}
	// The old refresh token may stop working as soon as AH gets this request. So a
	// client that hangs up must not end it, or the login is lost.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), refreshTimeout)
	defer cancel()
	var tok tokenResponse
	if err := doAHPost(ctx, "/mobile-auth/v1/auth/token/refresh", reqBody, &tok); err != nil {
		var statusErr *ahStatusError
		if errors.As(err, &statusErr) && statusErr.status == http.StatusUnauthorized {
			rejectedRefreshToken.Store(&tf.RefreshToken)
		}
		return fmt.Errorf("refresh token: %w", err)
	}

	tf.AccessToken = tok.AccessToken
	tf.RefreshToken = tok.RefreshToken
	if tok.ExpiresIn > 0 {
		tf.ExpiresAt = time.Now().Add(time.Duration(tok.ExpiresIn) * time.Second)
	}
	if err := SaveTokens(path, tf); err != nil {
		return err
	}
	_, err = ReloadClient(path) // the client in use still has the old token
	return err
}

// exchangeCode exchanges an auth code for tokens.
func exchangeCode(ctx context.Context, code string) (*tokenFile, error) {
	reqBody := map[string]string{
		"clientId": ahClientID,
		"code":     code,
	}
	var tok tokenResponse
	if err := doAHPost(ctx, "/mobile-auth/v1/auth/token", reqBody, &tok); err != nil {
		return nil, fmt.Errorf("exchange code: %w", err)
	}

	tf := &tokenFile{
		AccessToken:  tok.AccessToken,
		RefreshToken: tok.RefreshToken,
		MemberID:     tok.MemberID,
	}
	if tok.ExpiresIn > 0 {
		tf.ExpiresAt = time.Now().Add(time.Duration(tok.ExpiresIn) * time.Second)
	}
	return tf, nil
}

// ahStatusError is an error response of the AH API.
type ahStatusError struct {
	status int
	body   string
}

func (e *ahStatusError) Error() string { return fmt.Sprintf("AH API error %d: %s", e.status, e.body) }

// doAHPost posts JSON to an AH API path and decodes the response into result.
func doAHPost(ctx context.Context, path string, body, result any) error {
	data, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("marshal request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, ahAPIBase+path, bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("User-Agent", ahUserAgent)
	req.Header.Set("x-client-name", ahClientID)
	req.Header.Set("x-client-version", ahClientVersion)
	req.Header.Set("x-application", "AHWEBSHOP")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("read response: %w", err)
	}
	if resp.StatusCode >= 400 {
		return &ahStatusError{resp.StatusCode, string(respBody)}
	}
	if result != nil {
		if err := json.Unmarshal(respBody, result); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
	}
	return nil
}
