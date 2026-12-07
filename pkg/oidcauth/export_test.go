package oidcauth

import (
	"bytes"
	"testing"
)

// The fake provider and the test client, for the tests of this directory
// that live in package oidcauth_test (signinprompt_test.go): they draw the
// TUI's sign-in panel, which imports nothing of this package's internals.

// NewFakeIdPForTest is newFakeIdP.
func NewFakeIdPForTest(t *testing.T) *fakeIdP { return newFakeIdP(t) }

// NewDeviceClientForTest is newTestClient on the device flow: the prompt
// text lands in the buffer, and the clock moves instead of sleeping.
func NewDeviceClientForTest(t *testing.T, f *fakeIdP, opts ...Option) (*Client, *bytes.Buffer) {
	c, prompt, _ := newTestClient(t, f, f.config(FlowDevice), opts...)
	return c, prompt
}

// ScriptDevice sets the device grant's poll answers ("" approves).
func (f *fakeIdP) ScriptDevice(answers ...string) { f.device = answers }

// TokensIssued is every token the provider handed out.
func (f *fakeIdP) TokensIssued() []string { return f.tokensIssued() }
