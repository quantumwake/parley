package oidcauth_test

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	xansi "github.com/charmbracelet/x/ansi"

	"github.com/quantumwake/parley/pkg/oidcauth"
	"github.com/quantumwake/parley/pkg/tui/widget"
)

// A device sign-in drawn by the TUI's panel, end to end against the fake
// provider: the panel shows the address and the code while waiting, says
// signed in when done, and no token the provider issued is ever on it,
// nor in the prompt text, nor in what login printed for the person.
func TestTheSignInPanelNeverShowsAToken(t *testing.T) {
	f := oidcauth.NewFakeIdPForTest(t)
	f.ScriptDevice("authorization_pending", "slow_down", "")
	theme := widget.Theme{Color: true, Dark: true}
	panel := widget.SignInPanel{State: widget.SignInStarting}
	var drawn []string
	draw := func() { drawn = append(drawn, xansi.Strip(panel.View(100, time.Now(), theme))) }
	draw()

	var prompts []oidcauth.SignInPrompt
	c, promptText := oidcauth.NewDeviceClientForTest(t, f, oidcauth.WithSignInPrompt(func(p oidcauth.SignInPrompt) {
		prompts = append(prompts, p)
		panel.Issuer, panel.URL, panel.URLComplete, panel.Code, panel.Expires = p.Issuer, p.URL, p.URLComplete, p.UserCode, p.Expires
		panel.State = widget.SignInWaiting
		draw()
	}))

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var out bytes.Buffer
	if err := oidcauth.RunLogin(ctx, c, &out); err != nil {
		t.Fatal(err)
	}

	panel.State, panel.Message = widget.SignInDone, out.String()
	draw()

	if len(prompts) != 1 || prompts[0].UserCode != "WDJB-MJHT" || !strings.HasSuffix(prompts[0].URL, "/device") || prompts[0].Expires.IsZero() {
		t.Fatalf("prompts %+v", prompts)
	}

	waiting, done := drawn[1], drawn[len(drawn)-1]
	for _, want := range []string{"1. open", prompts[0].URL, "2. enter  WDJB-MJHT", "waiting for approval", "esc cancels"} {
		if !strings.Contains(waiting, want) {
			t.Fatalf("the waiting panel does not say %q:\n%s", want, waiting)
		}
	}

	if !strings.Contains(done, "✓ signed in") || !strings.Contains(done, "Signed in to") {
		t.Fatalf("the done panel:\n%s", done)
	}

	tokens := f.TokensIssued()
	if len(tokens) == 0 {
		t.Fatal("the provider issued nothing; the check would prove nothing")
	}

	everything := strings.Join(append(drawn, promptText.String(), out.String()), "\n")
	for _, tok := range tokens {
		if strings.Contains(everything, tok) {
			t.Fatalf("a token reached the screen: %.12s...", tok)
		}
	}

	for _, p := range prompts {
		for _, tok := range tokens {
			if strings.Contains(p.URL+p.URLComplete+p.UserCode+p.Issuer, tok) {
				t.Fatalf("the prompt carries a token: %.12s...", tok)
			}
		}
	}
}
