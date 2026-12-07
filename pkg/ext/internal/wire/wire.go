// Package wire is the framing both ends of the stdio transport share:
// JSON-RPC 2.0 messages, one JSON object per line.
//
// Newline-delimited JSON, not LSP's Content-Length headers, because an
// extension may be written in any language and every language's stock
// JSON encoder already writes a frame this way: encode compactly, append
// "\n", flush. A JSON encoder escapes every newline inside a string, so a
// raw newline can only end a frame, and no header parser is needed on
// either side. MCP's stdio transport, which parley already serves, frames
// the same way. Content-Length buys binary payloads, which this protocol
// does not carry.
//
// A frame is bounded (MaxFrame): a peer that writes an endless line is a
// malformed peer, and the reader says so instead of growing without end.
package wire

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"unicode/utf8"

	"github.com/quantumwake/parley/pkg/ext"
)

// DefaultMaxFrame bounds one message, in both directions (ext.MaxFrame).
const DefaultMaxFrame = ext.MaxFrame

// ErrFrameTooLarge is a line longer than the reader's bound.
var ErrFrameTooLarge = errors.New("frame exceeds the maximum size")

// Message is any JSON-RPC 2.0 message. Exactly one shape is valid at a
// time: a request (method and id), a notification (method, no id) or a
// response (id, and result or error).
type Message struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *ext.Error      `json:"error,omitempty"`
}

// Kind of a decoded message.
type Kind int

const (
	Request Kind = iota + 1
	Notification
	Response
)

// Classify checks m against JSON-RPC 2.0 and says which shape it is.
func (m *Message) Classify() (Kind, error) {
	if m.JSONRPC != "2.0" {
		return 0, fmt.Errorf("jsonrpc is %q, not \"2.0\"", m.JSONRPC)
	}

	hasID := len(m.ID) > 0
	if m.Method != "" {
		if m.Result != nil || m.Error != nil {
			return 0, errors.New("a message with a method carries a result or error")
		}
		if hasID {
			return Request, nil
		}
		return Notification, nil
	}

	if !hasID {
		return 0, errors.New("a message with neither method nor id")
	}
	if (m.Result != nil) == (m.Error != nil) {
		return 0, errors.New("a response must carry exactly one of result and error")
	}

	return Response, nil
}

// Reader reads one frame at a time.
type Reader struct {
	br  *bufio.Reader
	max int
}

// NewReader reads frames from r, refusing any longer than max bytes
// (DefaultMaxFrame when max <= 0).
func NewReader(r io.Reader, max int) *Reader {
	if max <= 0 {
		max = DefaultMaxFrame
	}

	return &Reader{br: bufio.NewReaderSize(r, 64<<10), max: max}
}

// Next returns the next message. Blank lines are skipped. A line that is
// not UTF-8, or not a JSON-RPC message, is an error, and so is a partial
// line at EOF: the caller ends the peer either way. (encoding/json would
// quietly replace invalid UTF-8; the protocol says frames are UTF-8, so the
// reader holds peers to it.)
func (r *Reader) Next() (Message, error) {
	for {
		line, err := r.line()
		if err != nil {
			return Message{}, err
		}
		if len(line) == 0 {
			continue
		}

		if !utf8.Valid(line) {
			return Message{}, errors.New("malformed frame: not UTF-8")
		}

		var m Message
		if err := json.Unmarshal(line, &m); err != nil {
			return Message{}, fmt.Errorf("malformed frame: %w", err)
		}
		if _, err := m.Classify(); err != nil {
			return Message{}, fmt.Errorf("malformed frame: %w", err)
		}

		return m, nil
	}
}

func (r *Reader) line() ([]byte, error) {
	var buf []byte
	for {
		chunk, err := r.br.ReadSlice('\n')
		if len(buf)+len(chunk) > r.max+1 {
			return nil, ErrFrameTooLarge
		}
		buf = append(buf, chunk...)

		switch {
		case err == nil:
			return bytes.TrimSpace(buf), nil
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		case errors.Is(err, io.EOF) && len(bytes.TrimSpace(buf)) > 0:
			return nil, fmt.Errorf("malformed frame: %w", io.ErrUnexpectedEOF)
		default:
			return nil, err
		}
	}
}

// Writer writes whole frames; concurrent writes never interleave.
type Writer struct {
	mu sync.Mutex
	w  io.Writer
}

// NewWriter writes frames to w.
func NewWriter(w io.Writer) *Writer {
	return &Writer{w: w}
}

// Write encodes m as one line and writes it in a single call.
func (w *Writer) Write(m Message) error {
	b, err := Encode(m)
	if err != nil {
		return err
	}

	return w.WriteFrame(b)
}

// WriteFrame writes an already encoded frame.
func (w *Writer) WriteFrame(b []byte) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, err := w.w.Write(b)
	return err
}

// Encode is m as one frame, newline included.
func Encode(m Message) ([]byte, error) {
	m.JSONRPC = "2.0"
	b, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}

	return append(b, '\n'), nil
}

// Params encodes v as a message's params or result.
func Params(v any) (json.RawMessage, error) {
	if v == nil {
		return json.RawMessage(`{}`), nil
	}

	return json.Marshal(v)
}
