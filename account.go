package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"strings"

	appie "github.com/gwillem/appie-go"
)

var errWrongAccount = errors.New("this server belongs to another Albert Heijn account")

// acceptLogin returns the function that takes the tokens of a new login. It stores
// them only if the account's e-mail address is allowedEmail, or if that is empty.
func acceptLogin(allowedEmail, tokensPath string) func(context.Context, *tokenFile) error {
	return func(ctx context.Context, tokens *tokenFile) error {
		if allowedEmail != "" {
			c := appie.New(appie.WithBaseURL(ahAPIBase), appie.WithTokens(tokens.AccessToken, tokens.RefreshToken))
			member, err := c.GetMember(ctx)
			if err != nil {
				return fmt.Errorf("identify account: %w", err)
			}
			if !strings.EqualFold(strings.TrimSpace(member.Email), strings.TrimSpace(allowedEmail)) {
				return errWrongAccount
			}
		}
		if err := SaveTokens(tokensPath, tokens); err != nil {
			return err
		}
		_, err := ReloadClient()
		return err
	}
}

// loggedIn reports whether the AH login still works, refreshing it if needed. If AH
// cannot be reached, it assumes so.
func loggedIn(ctx context.Context, tokensPath string) bool {
	if IsAuthenticated(tokensPath) {
		_ = RefreshIfNeeded(ctx, tokensPath) // a refusal shows in IsAuthenticated
	}
	return IsAuthenticated(tokensPath)
}

func randomToken() string { return rand.Text() + rand.Text() }
