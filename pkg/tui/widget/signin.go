package widget

import (
	"fmt"
	"strings"
	"time"

	xansi "github.com/charmbracelet/x/ansi"
)

// SignInState is where a sign-in drawn by SignInPanel is.
type SignInState int

const (
	SignInStarting  SignInState = iota // asking the provider for a code
	SignInWaiting                      // the code is out: waiting for the person to approve
	SignInDone                         // signed in
	SignInFailed                       // refused, expired, or an error
	SignInCancelled                    // the person cancelled it here
)

// SignInPanel is a sign-in in progress, as a person approves it: the
// address to open and the code to enter (device flow), or the link the
// browser was sent to (browser flow), then the outcome.
//
// It holds only what is safe on a screen. A caller fills it from
// oidcauth.SignInPrompt, which carries no token, no device code and no
// PKCE verifier, and from what the login printed for a person.
type SignInPanel struct {
	Issuer      string
	URL         string
	URLComplete string
	Code        string // "" for the browser flow
	Expires     time.Time
	State       SignInState
	Message     string // the outcome, as the login said it
}

// View draws the panel at width.
//
//	SIGN IN · https://idp.example.com
//	  1. open   https://idp.example.com/device
//	  2. enter  WDJB-MJHT
//	     (or open https://idp.example.com/device?user_code=WDJB-MJHT)
//	  waiting for approval · the code expires in 9:41 · esc cancels
func (p SignInPanel) View(width int, now time.Time, t Theme) string {
	lines := []string{t.Strong().Render("SIGN IN") + t.Dim().Render(" · "+orDash(p.Issuer))}
	switch {
	case p.State == SignInStarting:
		lines = append(lines, t.Dim().Render("  asking the provider for a sign-in code… · esc cancels"))
	case p.Code != "":
		lines = append(lines,
			"  1. open   "+t.Accent().Render(p.URL),
			"  2. enter  "+t.Strong().Render(p.Code))
		if p.URLComplete != "" {
			lines = append(lines, t.Dim().Render("     (or open "+p.URLComplete+")"))
		}
	case p.URL != "":
		lines = append(lines, "  a browser was opened to sign in; if it did not open, visit:", "  "+t.Accent().Render(p.URL))
	}

	lines = append(lines, p.status(now, t)...)
	var out []string
	for _, l := range lines {
		out = append(out, wrapIndented(l, max(width, 20))...)
	}

	return strings.Join(out, "\n")
}

// wrapIndented wraps a line to width, its continuation lines indented as
// far as the line itself.
func wrapIndented(line string, width int) []string {
	plain := xansi.Strip(line)
	indent := len(plain) - len(strings.TrimLeft(plain, " "))
	if indent >= width/2 {
		indent = 0
	}

	pad := strings.Repeat(" ", indent)
	wrapped := strings.Split(xansi.Wrap(line, width-indent, " /?&"), "\n")
	for i := 1; i < len(wrapped); i++ {
		wrapped[i] = pad + strings.TrimLeft(wrapped[i], " ")
	}

	return wrapped
}

// status is the panel's last lines: what it is waiting for, or how it
// ended.
func (p SignInPanel) status(now time.Time, t Theme) []string {
	switch p.State {
	case SignInWaiting:
		line := "  waiting for approval"
		if !p.Expires.IsZero() {
			line += " · the code expires in " + countdown(p.Expires.Sub(now))
		}

		return []string{t.Accent().Render(line) + t.Dim().Render(" · esc cancels")}
	case SignInDone:
		return append([]string{t.Accent().Render("  ✓ signed in")}, indented(p.Message)...)
	case SignInFailed:
		return append([]string{t.Accent().Render("  ✗ not signed in")}, indented(p.Message)...)
	case SignInCancelled:
		return []string{t.Dim().Render("  cancelled; nothing was stored")}
	}

	return nil
}

func countdown(d time.Duration) string {
	if d <= 0 {
		return "0:00"
	}

	s := int(d.Round(time.Second).Seconds())
	return fmt.Sprintf("%d:%02d", s/60, s%60)
}

func indented(text string) []string {
	var out []string
	for _, l := range strings.Split(strings.TrimSpace(text), "\n") {
		if strings.TrimSpace(l) == "" {
			continue
		}

		out = append(out, "    "+l)
	}

	return out
}

func orDash(s string) string {
	if s == "" {
		return "—"
	}

	return s
}
