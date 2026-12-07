package wire

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestReaderSkipsBlankLinesAndReadsFrames(t *testing.T) {
	r := NewReader(strings.NewReader("\n\r\n{\"jsonrpc\":\"2.0\",\"method\":\"presence\"}\n"), 0)

	m, err := r.Next()
	if err != nil {
		t.Fatal(err)
	}
	if m.Method != "presence" {
		t.Fatalf("method %q", m.Method)
	}
	if _, err := r.Next(); !errors.Is(err, io.EOF) {
		t.Fatalf("want EOF, got %v", err)
	}
}

func TestReaderRefusesAnOverlongLine(t *testing.T) {
	line := `{"jsonrpc":"2.0","method":"x","params":"` + strings.Repeat("a", 200<<10) + "\"}\n"
	r := NewReader(strings.NewReader(line), 64<<10)

	if _, err := r.Next(); !errors.Is(err, ErrFrameTooLarge) {
		t.Fatalf("want ErrFrameTooLarge, got %v", err)
	}
}

func TestReaderRefusesAPartialFrameAtEOF(t *testing.T) {
	r := NewReader(strings.NewReader(`{"jsonrpc":"2.0","method":"x"`), 0)

	if _, err := r.Next(); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("want ErrUnexpectedEOF, got %v", err)
	}
}

func TestClassify(t *testing.T) {
	cases := []struct {
		line string
		want Kind
		bad  bool
	}{
		{`{"jsonrpc":"2.0","id":1,"method":"hello","params":{}}`, Request, false},
		{`{"jsonrpc":"2.0","method":"presence","params":{}}`, Notification, false},
		{`{"jsonrpc":"2.0","id":1,"result":{}}`, Response, false},
		{`{"jsonrpc":"2.0","id":1,"result":null}`, Response, false},
		{`{"jsonrpc":"2.0","id":1,"error":{"code":-32601,"message":"no"}}`, Response, false},
		{`{"jsonrpc":"1.0","id":1,"result":{}}`, 0, true},
		{`{"jsonrpc":"2.0","id":1}`, 0, true},
		{`{"jsonrpc":"2.0","result":{}}`, 0, true},
		{`{"jsonrpc":"2.0","id":1,"result":{},"error":{"code":1,"message":"x"}}`, 0, true},
		{`{"jsonrpc":"2.0","id":1,"method":"x","result":{}}`, 0, true},
		{`not json`, 0, true},
	}

	for _, c := range cases {
		m, err := NewReader(strings.NewReader(c.line+"\n"), 0).Next()
		if c.bad {
			if err == nil {
				t.Errorf("%s: want an error", c.line)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", c.line, err)
			continue
		}
		if k, _ := m.Classify(); k != c.want {
			t.Errorf("%s: kind %d, want %d", c.line, k, c.want)
		}
	}
}

func TestEncodeIsOneLine(t *testing.T) {
	raw, err := Params(map[string]string{"text": "two\nlines"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := Encode(Message{Method: "log", Params: raw})
	if err != nil {
		t.Fatal(err)
	}

	if bytes.Count(b, []byte("\n")) != 1 || b[len(b)-1] != '\n' {
		t.Fatalf("frame is not one line: %q", b)
	}
	if !bytes.Contains(b, []byte(`"jsonrpc":"2.0"`)) {
		t.Fatalf("no version: %s", b)
	}
}

func TestReaderRefusesInvalidUTF8(t *testing.T) {
	r := NewReader(strings.NewReader("{\"jsonrpc\":\"2.0\",\"method\":\"log\",\"params\":{\"message\":\"\xff\"}}\n"), 0)

	if _, err := r.Next(); err == nil || !strings.Contains(err.Error(), "UTF-8") {
		t.Fatalf("want a UTF-8 error, got %v", err)
	}
}
