package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"

	appie "github.com/gwillem/appie-go"
)

// errOtherAccount rejects a login with another account than AH_ACCOUNT_EMAIL.
var errOtherAccount = errors.New("this server is tied to another Albert Heijn account")

// checkOwner returns an error unless member has the email address owner. An
// empty owner allows every account.
func checkOwner(member *appie.Member, owner string) error {
	if owner != "" && !strings.EqualFold(strings.TrimSpace(member.Email), owner) {
		return errOtherAccount
	}
	return nil
}

// acceptLogin returns the function that stores the tokens of a new login, together
// with the account that they belong to. It accepts only the account of owner, if set,
// and keeps the current login otherwise.
func acceptLogin(tokensPath, owner string) func(context.Context, *tokenFile) error {
	return func(ctx context.Context, tokens *tokenFile) error {
		c := appie.New(appie.WithBaseURL(ahAPIBase), appie.WithTokens(tokens.AccessToken, tokens.RefreshToken))
		member, err := c.GetMember(ctx)
		if err != nil {
			return fmt.Errorf("identify account: %w", err)
		}
		if member.ID == "" {
			return errors.New("identify account: AH returned no member ID")
		}
		if err := checkOwner(member, owner); err != nil {
			return err
		}
		tokens.MemberID = member.ID
		refreshMu.Lock()
		defer refreshMu.Unlock()
		if err := SaveTokens(tokensPath, tokens); err != nil {
			return err
		}
		_, err = ReloadClient(tokensPath)
		return err
	}
}

// logout forgets the login.
func logout(tokensPath string) error {
	refreshMu.Lock()
	defer refreshMu.Unlock()
	if err := os.Remove(tokensPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove tokens: %w", err)
	}
	_, err := ReloadClient(tokensPath)
	return err
}

// enforceOwner ends a login from before owner was set if it is of another account. It
// returns an error if it did, or if it could not find out.
func enforceOwner(ctx context.Context, tokensPath, owner string) error {
	if owner == "" || !IsAuthenticated(tokensPath) {
		return nil
	}
	if err := RefreshIfNeeded(ctx, tokensPath); err != nil {
		return err
	}
	c, err := ReloadClient(tokensPath)
	if err != nil {
		return err
	}
	member, err := c.GetMember(ctx)
	if err != nil {
		return err
	}
	if err := checkOwner(member, owner); err != nil {
		return errors.Join(err, logout(tokensPath))
	}
	return nil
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
