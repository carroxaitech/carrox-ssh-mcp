package transport

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
)

func TestAutoStdio_NDJSON(t *testing.T) {
	reqJSON := `{"jsonrpc":"2.0","id":1,"method":"ping"}` + "\n"
	var out bytes.Buffer
	conn := NewAutoStdioConn(strings.NewReader(reqJSON), &out)
	defer conn.Close()

	msg, err := conn.Read(context.Background())
	if err != nil {
		t.Fatalf("Read failed: %v", err)
	}
	if _, ok := msg.(*jsonrpc.Request); !ok {
		t.Fatalf("expected Request, got %T", msg)
	}

	resp := &jsonrpc.Response{ID: msg.(*jsonrpc.Request).ID, Result: []byte(`{}`)}
	if err := conn.Write(context.Background(), resp); err != nil {
		t.Fatalf("Write failed: %v", err)
	}
	if strings.HasPrefix(out.String(), "Content-Length:") {
		t.Fatalf("expected raw NDJSON response, got header-framed: %q", out.String())
	}
	if !strings.HasSuffix(out.String(), "\n") {
		t.Fatalf("expected trailing newline, got: %q", out.String())
	}
}

func TestAutoStdio_ContentLength(t *testing.T) {
	body := `{"jsonrpc":"2.0","id":2,"method":"ping"}`
	framed := fmt.Sprintf("Content-Length: %d\r\n\r\n%s", len(body), body)
	var out bytes.Buffer
	conn := NewAutoStdioConn(strings.NewReader(framed), &out)
	defer conn.Close()

	msg, err := conn.Read(context.Background())
	if err != nil {
		t.Fatalf("Read failed: %v", err)
	}
	resp := &jsonrpc.Response{ID: msg.(*jsonrpc.Request).ID, Result: []byte(`{}`)}
	if err := conn.Write(context.Background(), resp); err != nil {
		t.Fatalf("Write failed: %v", err)
	}
	if !strings.HasPrefix(out.String(), "Content-Length: ") {
		t.Fatalf("expected Content-Length response, got: %q", out.String())
	}
}

func TestAutoStdio_ReadRespectsContextCancel(t *testing.T) {
	pr, pw := io.Pipe()
	defer pw.Close()
	defer pr.Close()

	var out bytes.Buffer
	conn := NewAutoStdioConn(pr, &out)
	defer conn.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancel()

	_, err := conn.Read(ctx)
	if err == nil || err != context.DeadlineExceeded {
		t.Fatalf("expected context.DeadlineExceeded, got %v", err)
	}
}
