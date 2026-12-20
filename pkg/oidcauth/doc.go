// Package oidcauth is parley's OpenID Connect sign-in client: the part of
// the `oidc` auth kind that runs on the person's machine.
//
// In plain words: a person signs in once (`parley login`), in a browser or
// with a code typed on another device. parley keeps the identity
// provider's refresh token in the profile's tokens/oidc.json. Every later
// parley process, including a `parley wait` that runs for hours with
// nobody at the keyboard, asks `parley auth id-token` for a current
// id_token. That answers from the cache while the token has more than a
// minute left, and otherwise trades the refresh token for a new one.
//
// Why it is shaped this way (statefs directory constraints):
//
//   - An identity known only through an identity provider holds no durable
//     credential: no keypair, api key or password. Every token exchange
//     presents a fresh id_token.
//   - The acting token the directory mints never outlives the id_token, so
//     a long `wait` needs an unattended token source: a refresh token, not
//     a browser.
//   - The statefs CLI runs STATEFS_ID_TOKEN_COMMAND through /bin/sh -c on every
//     exchange, with a 30 s timeout, a 64 KiB output cap, and stdin closed.
//     It wants exactly one token on stdout. RunIDToken keeps that contract.
//
// What it guards:
//
//   - Public client only. A CLI cannot keep a secret, so a config carrying
//     a client secret is refused (ErrClientSecret). The code flow uses PKCE
//     S256; the device grant (RFC 8628) needs no secret.
//   - The code flow listens on 127.0.0.1 only (RFC 8252 §7.3), on a random
//     port unless the profile fixes redirect_port, and checks state and
//     nonce.
//   - Discovery must name the configured issuer; id_tokens must carry that
//     iss, an aud containing the client_id, a future exp, and the nonce.
//     These checks are advisory: the directory verifies the signature.
//   - Refresh runs under an exclusive lock on tokens/.lock and re-reads the
//     store once it holds the lock. Many parley processes on one laptop
//     would otherwise race a rotating refresh token, and the provider's
//     reuse detection would revoke the whole sign-in.
//   - Login saves under the same lock, so a refresh in flight can neither
//     clear nor overwrite a sign-in that just finished.
//   - A refresh POST is started only with enough of the caller's deadline
//     left (else ErrBusy, nothing spent); once sent, it and the save of
//     its rotated refresh token finish under their own short bound even if
//     the caller gives up, because a rotated token lost is a sign-in lost.
//   - invalid_grant clears the store (only if it still holds the refresh
//     token that was refused) and answers ErrSignInRequired.
//   - Token, device and revocation POSTs never follow a redirect, and the
//     provider's error text is stripped of control characters and capped.
//   - Tokens never appear in an error, a prompt or a log line.
//
// Known and accepted: the authorize URL is passed to the browser opener
// as an argument, so other local users can see it in `ps` for a moment.
// It carries the state, the nonce and the PKCE challenge, never the
// verifier, so an observer cannot redeem a code; at most they can send a
// forged callback, which is ignored. That is acceptable on a single-user
// machine; on a shared host prefer flow device.
//
// The package has no command-line framework in it. The parley command
// mounts Client.Login, Client.Logout and RunIDToken as `parley login`,
// `parley logout` and `parley auth id-token` (cmd/parley/login.go).
package oidcauth
