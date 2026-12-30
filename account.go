package main

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"

	appie "github.com/gwillem/appie-go"
)

// acceptLogin returns the function that stores the tokens of a new login, together
// with the account that they belong to.
func acceptLogin(tokensPath string) func(context.Context, *tokenFile) error {
	return func(ctx context.Context, tokens *tokenFile) error {
		c := appie.New(appie.WithBaseURL(ahAPIBase), appie.WithTokens(tokens.AccessToken, tokens.RefreshToken))
		member, err := c.GetMember(ctx)
		if err != nil {
			return fmt.Errorf("identify account: %w", err)
		}
		if member.ID == "" {
			return errors.New("identify account: AH returned no member ID")
		}
		tokens.MemberID = member.ID
		// Keeps a refresh from writing the previous account back, and requests from
		// using its client after the new tokens are stored.
		refreshMu.Lock()
		defer refreshMu.Unlock()
		if err := SaveTokens(tokensPath, tokens); err != nil {
			return err
		}
		_, err = ReloadClient()
		return err
	}
}

// currentAccount returns the ID of the AH account that is logged in, refreshing the
// login if needed, or "" if there is none. If AH cannot be reached, it assumes that
// the login still works.
func currentAccount(ctx context.Context, tokensPath string) string {
	account := subscriberAccount(ctx, tokensPath)
	if account == unknownAccount {
		return ""
	}
	return account
}

// unknownAccount stands for the account of a tokens file without a member ID, which
// older versions wrote.
const unknownAccount = "unknown"

// subscriberAccount is currentAccount, but returns unknownAccount for a login that
// does not say whose it is, so that event subscriptions work with it.
func subscriberAccount(ctx context.Context, tokensPath string) string {
	if IsAuthenticated(tokensPath) {
		_ = RefreshIfNeeded(ctx, tokensPath) // a refusal shows in IsAuthenticated
	}
	if !IsAuthenticated(tokensPath) {
		return ""
	}
	tokens, err := LoadTokens(tokensPath)
	if err != nil || tokens == nil {
		return ""
	}
	return cmp.Or(tokens.MemberID, unknownAccount)
}

func randomToken() string { return rand.Text() + rand.Text() }
