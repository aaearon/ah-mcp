package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestLoginOfOwnerOnly(t *testing.T) {
	_, tokens := startFakeLogin(t) // the account that logs in is me@example.com
	ctx := context.Background()
	mine := &tokenFile{AccessToken: "mine", RefreshToken: "mine", MemberID: "7", ExpiresAt: time.Now().Add(time.Hour)}
	if err := SaveTokens(tokens, mine); err != nil {
		t.Fatal(err)
	}

	r := startRelay(t, tokens)
	r.accept = acceptLogin(tokens, "owner@example.com")
	loginURL, done, err := r.begin(func(string) string { t.Error("login went on"); return "" })
	if err != nil {
		t.Fatal(err)
	}
	b := newBrowser(t)
	b.get(loginURL)
	b.get(r.host + "/login/ingelogd")
	if err := <-done; !errors.Is(err, errOtherAccount) {
		t.Errorf("got %v", err)
	}
	if status, page := b.get(r.host + "/callback"); status != 403 || !strings.Contains(page, "tied to another") {
		t.Errorf("browser ends on %d %q", status, page)
	}
	if got := currentAccount(ctx, tokens); got != "7" {
		t.Errorf("the login of the owner was replaced by %q", got)
	}

	if err := acceptLogin(tokens, "Me@Example.com")(ctx, &tokenFile{AccessToken: "a", RefreshToken: "r"}); err != nil {
		t.Error(err)
	}
	if got := currentAccount(ctx, tokens); got != "1" {
		t.Errorf("the owner has account %q", got)
	}
}

func TestEnforceOwner(t *testing.T) {
	_, tokens := startFakeLogin(t)
	ctx := context.Background()
	if err := enforceOwner(ctx, tokens, "me@example.com"); err != nil {
		t.Errorf("without a login: %v", err)
	}
	for _, tc := range []struct {
		owner string
		want  bool // the login stays
	}{{"", true}, {"me@example.com", true}, {"owner@example.com", false}} {
		if err := SaveTokens(tokens, &tokenFile{AccessToken: "a", RefreshToken: "r", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
			t.Fatal(err)
		}
		if err := enforceOwner(ctx, tokens, tc.owner); (err == nil) != tc.want || IsAuthenticated(tokens) != tc.want {
			t.Errorf("owner %q: got %v, logged in %v", tc.owner, err, IsAuthenticated(tokens))
		}
	}
}

// TestLogoutDuringRefresh checks that a refresh does not bring back a login that ended.
func TestLogoutDuringRefresh(t *testing.T) {
	f, tokens := startFakeLogin(t)
	f.blockRefresh = make(chan struct{})
	if err := SaveTokens(tokens, &tokenFile{AccessToken: "old", RefreshToken: "r"}); err != nil {
		t.Fatal(err)
	}
	refreshed, loggedOut := make(chan error, 1), make(chan error, 1)
	go func() { refreshed <- RefreshIfNeeded(context.Background(), tokens) }()
	<-f.blockRefresh
	go func() { loggedOut <- logout(tokens) }()
	time.Sleep(20 * time.Millisecond) // lets a logout that does not wait finish first
	f.blockRefresh <- struct{}{}
	if err := errors.Join(<-refreshed, <-loggedOut); err != nil {
		t.Fatal(err)
	}
	if IsAuthenticated(tokens) {
		t.Error("still logged in")
	}
}

// TestRefreshSurvivesHangUp checks that the new refresh token is stored if the client
// goes away, because AH does not accept the old one again.
func TestRefreshSurvivesHangUp(t *testing.T) {
	f, tokens := startFakeLogin(t)
	f.blockRefresh = make(chan struct{})
	if err := SaveTokens(tokens, &tokenFile{AccessToken: "old", RefreshToken: "r"}); err != nil {
		t.Fatal(err)
	}
	ctx, hangUp := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- RefreshIfNeeded(ctx, tokens) }()
	<-f.blockRefresh
	hangUp()
	time.Sleep(20 * time.Millisecond)
	f.blockRefresh <- struct{}{}
	if err := <-done; err != nil {
		t.Error(err)
	}
	if got, err := LoadTokens(tokens); err != nil || got.RefreshToken != "r1" {
		t.Errorf("got %+v, %v", got, err)
	}
}

// TestClientDoesNotRefresh checks that only RefreshIfNeeded refreshes, under its lock.
func TestClientDoesNotRefresh(t *testing.T) {
	f, tokens := startFakeLogin(t)
	if err := SaveTokens(tokens, &tokenFile{AccessToken: "old", RefreshToken: "r", ExpiresAt: time.Now().Add(-time.Hour)}); err != nil {
		t.Fatal(err)
	}
	c, err := ReloadClient(tokens)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.GetMember(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := f.refreshes.Load(); n != 0 {
		t.Errorf("the client refreshed %d times", n)
	}
}
