package transport

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

// IsolateStdout redirects os.Stdout to os.Stderr and returns the original
// stdout file handle exclusively for MCP protocol framing.
func IsolateStdout() *os.File {
	protoOut := os.Stdout
	os.Stdout = os.Stderr
	return protoOut
}

// AutoStdioTransport implements mcp.Transport with automatic detection of
// Content-Length header framing (e.g. Codex) and newline-delimited JSON
// (e.g. Claude Code, Antigravity, Gemini CLI).
type AutoStdioTransport struct {
	In  io.Reader
	Out io.Writer
}

func (t *AutoStdioTransport) Connect(context.Context) (sdkmcp.Connection, error) {
	in := t.In
	if in == nil {
		in = os.Stdin
	}
	out := t.Out
	if out == nil {
		out = os.Stdout
	}
	return NewAutoStdioConn(in, out), nil
}

type wireMode int32

const (
	wireModeUnknown wireMode = iota
	wireModeRaw
	wireModeHeader
)

type readItem struct {
	msg jsonrpc.Message
	err error
}

// AutoStdioConn is a thread-safe, context-cancellable stdio JSON-RPC connection.
type AutoStdioConn struct {
	reader  *bufio.Reader
	writer  io.Writer
	writeMu sync.Mutex
	mode    atomic.Int32

	msgCh    chan readItem
	closed   chan struct{}
	closeOne sync.Once
	rawDec   *json.Decoder
}

func NewAutoStdioConn(r io.Reader, w io.Writer) *AutoStdioConn {
	c := &AutoStdioConn{
		reader: bufio.NewReaderSize(r, 64*1024),
		writer: w,
		msgCh:  make(chan readItem, 16),
		closed: make(chan struct{}),
	}
	go c.readLoop()
	return c
}

func (c *AutoStdioConn) SessionID() string {
	return ""
}

func (c *AutoStdioConn) readLoop() {
	defer close(c.msgCh)

	for {
		mode := wireMode(c.mode.Load())
		if mode == wireModeUnknown {
			detected, err := c.detectWireMode()
			if err != nil {
				c.pushRead(readItem{err: err})
				return
			}
			c.mode.Store(int32(detected))
			mode = detected
		}

		var raw []byte
		var err error
		switch mode {
		case wireModeHeader:
			raw, err = c.readHeaderMessage()
		case wireModeRaw:
			raw, err = c.readRawMessage()
		default:
			err = fmt.Errorf("unsupported wire mode %d", mode)
		}
		if err != nil {
			c.pushRead(readItem{err: err})
			return
		}

		msg, err := jsonrpc.DecodeMessage(raw)
		if err != nil {
			c.pushRead(readItem{err: fmt.Errorf("decode jsonrpc message: %w", err)})
			return
		}
		if !c.pushRead(readItem{msg: msg}) {
			return
		}
	}
}

func (c *AutoStdioConn) pushRead(item readItem) bool {
	select {
	case c.msgCh <- item:
		return true
	case <-c.closed:
		return false
	}
}

func (c *AutoStdioConn) Read(ctx context.Context) (jsonrpc.Message, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-c.closed:
		return nil, io.EOF
	case item, ok := <-c.msgCh:
		if !ok {
			return nil, io.EOF
		}
		return item.msg, item.err
	}
}

func (c *AutoStdioConn) Write(ctx context.Context, msg jsonrpc.Message) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-c.closed:
		return io.ErrClosedPipe
	default:
	}

	data, err := jsonrpc.EncodeMessage(msg)
	if err != nil {
		return fmt.Errorf("encode jsonrpc message: %w", err)
	}

	c.writeMu.Lock()
	defer c.writeMu.Unlock()

	switch wireMode(c.mode.Load()) {
	case wireModeHeader:
		if _, err := fmt.Fprintf(c.writer, "Content-Length: %d\r\n\r\n", len(data)); err != nil {
			return err
		}
		_, err = c.writer.Write(data)
		return err
	case wireModeRaw, wireModeUnknown:
		buf := make([]byte, len(data)+1)
		copy(buf, data)
		buf[len(data)] = '\n'
		_, err = c.writer.Write(buf)
		return err
	default:
		return errors.New("unsupported wire mode")
	}
}

func (c *AutoStdioConn) Close() error {
	c.closeOne.Do(func() {
		close(c.closed)
	})
	return nil
}

func (c *AutoStdioConn) detectWireMode() (wireMode, error) {
	// Skip leading whitespace before inspecting framing prefix.
	for {
		b, err := c.reader.ReadByte()
		if err != nil {
			return wireModeUnknown, err
		}
		if b == ' ' || b == '\t' || b == '\r' || b == '\n' {
			continue
		}
		if err := c.reader.UnreadByte(); err != nil {
			return wireModeUnknown, err
		}
		break
	}

	peek, err := c.reader.Peek(16)
	if err != nil && err != bufio.ErrBufferFull && err != io.EOF {
		return wireModeUnknown, err
	}
	if len(peek) == 0 {
		if err == io.EOF {
			return wireModeUnknown, io.EOF
		}
		return wireModeUnknown, errors.New("empty stdio stream")
	}

	s := string(peek)
	if strings.HasPrefix(strings.ToLower(s), "content-length:") || strings.HasPrefix(strings.ToLower(s), "content-type:") {
		return wireModeHeader, nil
	}
	if s[0] == '{' || s[0] == '[' {
		return wireModeRaw, nil
	}
	return wireModeUnknown, fmt.Errorf("unable to detect stdio framing from prefix %q", s)
}

func (c *AutoStdioConn) readHeaderMessage() ([]byte, error) {
	var contentLength int
	firstRead := true

	for {
		line, err := c.reader.ReadString('\n')
		if err != nil {
			if err == io.EOF && firstRead && line == "" {
				return nil, io.EOF
			}
			if err == io.EOF {
				return nil, io.ErrUnexpectedEOF
			}
			return nil, fmt.Errorf("read header line: %w", err)
		}
		firstRead = false

		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			if contentLength == 0 {
				continue
			}
			break
		}

		colon := strings.IndexByte(trimmed, ':')
		if colon < 0 {
			return nil, fmt.Errorf("invalid header line %q", trimmed)
		}

		name := strings.TrimSpace(trimmed[:colon])
		value := strings.TrimSpace(trimmed[colon+1:])
		if strings.EqualFold(name, "Content-Length") {
			n, err := strconv.Atoi(value)
			if err != nil || n <= 0 {
				return nil, fmt.Errorf("invalid Content-Length %q", value)
			}
			contentLength = n
		}
	}

	if contentLength <= 0 {
		return nil, errors.New("missing Content-Length header")
	}

	data := make([]byte, contentLength)
	if _, err := io.ReadFull(c.reader, data); err != nil {
		return nil, err
	}
	return data, nil
}

func (c *AutoStdioConn) readRawMessage() ([]byte, error) {
	if c.rawDec == nil {
		c.rawDec = json.NewDecoder(c.reader)
	}
	var raw json.RawMessage
	if err := c.rawDec.Decode(&raw); err != nil {
		return nil, err
	}
	return raw, nil
}
