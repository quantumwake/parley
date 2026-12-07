//go:build unix

package plugin

import (
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/quantumwake/parley/pkg/netfence"
)

// relayAllow turns a request path into the upstream base URL. The URL is
// the daemon's, from the directory's allowlist. The request's Host is not
// an input.
type relayAllow func(path string) (base string, ok bool)

// relayClient does not follow redirects. A 307 belongs to the command,
// which is the side that knows a member moved.
//
// It has no total timeout: a live tail through the relay is a stream that
// stays open for minutes, and a total timeout cut every one at 30s. A
// member that does not answer is still bounded by the header timeout, and
// the command's own context ends the request when the command goes away.
var relayClient = &http.Client{
	Transport: relayTransport(),
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

// The daemon forwards to member URLs the directory handed out, so it dials
// through the profile's network fence like every other client.
func relayTransport() http.RoundTripper {
	t := netfence.Transport().Clone()
	t.ResponseHeaderTimeout = 30 * time.Second
	return t
}

// relayRefusedHeader marks an answer the daemon gave without sending
// anything upstream, so the command knows connecting directly is safe.
const relayRefusedHeader = "X-Parley-Relay-Refused"

func relayRefuse(w http.ResponseWriter, msg string) {
	w.Header().Set(relayRefusedHeader, "1")
	http.Error(w, msg, http.StatusForbidden)
}

// serveRelay listens on path and forwards each request allow accepts.
// The peer must be this uid. path must already be trusted by the caller
// that created the directory.
func serveRelay(path string, allow relayAllow) (net.Listener, error) {
	if err := os.MkdirAll(filepathDir(path), 0o700); err != nil {
		return nil, err
	}

	_ = os.Remove(path)
	ln, err := listenUnix(path)
	if err != nil {
		return nil, err
	}

	if err := os.Chmod(path, 0o600); err != nil {
		ln.Close()
		return nil, err
	}

	srv := &http.Server{
		Handler: relayHandler(allow),
		ConnContext: func(ctx context.Context, c net.Conn) context.Context {
			return context.WithValue(ctx, relayConnKey{}, c)
		},
	}
	go srv.Serve(ln)
	return ln, nil
}

func filepathDir(path string) string {
	i := strings.LastIndex(path, string(os.PathSeparator))
	if i < 0 {
		return "."
	}

	return path[:i]
}

func relayHandler(allow relayAllow) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !relayPeerOK(r) {
			http.Error(w, "relay: peer refused", http.StatusForbidden)
			return
		}

		base, ok := allow(r.URL.Path)
		if !ok || !strings.HasPrefix(base, "https://") {
			relayRefuse(w, "relay: not an allowed member")
			return
		}

		up, err := http.NewRequestWithContext(r.Context(), r.Method, strings.TrimRight(base, "/")+r.URL.RequestURI(), r.Body)
		if err != nil {
			http.Error(w, "relay: bad request", http.StatusBadRequest)
			return
		}

		for k, vs := range r.Header {
			if strings.EqualFold(k, "Host") || hopByHop(k, r.Header) {
				continue
			}

			for _, v := range vs {
				up.Header.Add(k, v)
			}
		}

		resp, err := relayClient.Do(up)
		if err != nil {
			http.Error(w, "relay: upstream", http.StatusBadGateway)
			return
		}

		defer resp.Body.Close()
		for k, vs := range resp.Header {
			// Only the daemon may say it refused. A member's answer that
			// carried the mark would make the command send an accepted
			// write a second time.
			if strings.EqualFold(k, relayRefusedHeader) || hopByHop(k, resp.Header) {
				continue
			}

			for _, v := range vs {
				w.Header().Add(k, v)
			}
		}

		w.WriteHeader(resp.StatusCode)
		copyFlushing(w, resp.Body)
	})
}

// hopByHop reports a header that belongs to one connection, not to the
// request: the standard ones, and any the Connection header names. The
// command dials the socket without keep-alive, so each request carries
// Connection: close; passed upstream, it closed the daemon's connection
// to the member after every answer, and the relay was slower than going
// direct (real-seat run, 2026-10-14). httputil.ReverseProxy drops the same.
func hopByHop(k string, h http.Header) bool {
	switch http.CanonicalHeaderKey(k) {
	case "Connection", "Keep-Alive", "Proxy-Connection", "Proxy-Authenticate",
		"Proxy-Authorization", "Te", "Trailer", "Transfer-Encoding", "Upgrade":
		return true
	}

	for _, v := range h.Values("Connection") {
		for _, name := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(name), k) {
				return true
			}
		}
	}

	return false
}

// copyFlushing hands each read to the command as it arrives. A live tail
// is a stream of batches; a plain io.Copy held them in the server's buffer
// until it filled, so the doorbell did not ring.
//
// The headers go first: a member opens /events with headers alone and
// sends rows only when there are some (statefs member events.go flushes
// on open), and a command that sees no headers on a quiet channel would
// give up at its own header timeout.
func copyFlushing(w http.ResponseWriter, body io.Reader) {
	rc := http.NewResponseController(w)
	_ = rc.Flush()
	buf := make([]byte, 32*1024)
	for {
		n, err := body.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return
			}

			_ = rc.Flush()
		}

		if err != nil {
			return
		}
	}
}

// relayPeerOK is split out so a test can substitute the uid the kernel
// reports. The default reads the connection the HTTP server accepted.
var relayPeerOK = func(r *http.Request) bool {
	c, ok := connFrom(r)
	if !ok {
		return false
	}

	uid, err := peerUID(c)
	return err == nil && uid == os.Getuid()
}

func connFrom(r *http.Request) (*net.UnixConn, bool) {
	c, ok := r.Context().Value(relayConnKey{}).(net.Conn)
	if !ok {
		return nil, false
	}

	u, ok := c.(*net.UnixConn)
	return u, ok
}

type relayConnKey struct{}
