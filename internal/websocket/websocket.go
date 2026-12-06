// Package websocket implements the RFC 6455 transport used by the public stream API.
package websocket

import (
	"bufio"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	TextMessage   byte = 1
	BinaryMessage byte = 2
	CloseMessage  byte = 8
	PingMessage   byte = 9
	PongMessage   byte = 10
)

const writeTimeout = 10 * time.Second

// ErrHandshake identifies a request that must receive an HTTP error before Upgrade.
var ErrHandshake = errors.New("invalid websocket handshake")

// ProtocolError reports a WebSocket transport violation.
type ProtocolError struct {
	Code    int
	Message string
}

func (e *ProtocolError) Error() string { return e.Message }

// CloseError reports a peer close frame.
type CloseError struct {
	Code   int
	Reason string
}

func (e *CloseError) Error() string { return "websocket closed by peer" }

// Conn owns one upgraded connection. Writes are serialized with control replies.
type Conn struct {
	conn    net.Conn
	reader  *bufio.Reader
	writeMu sync.Mutex
}

// Upgrade validates and completes a server-side WebSocket handshake.
func Upgrade(w http.ResponseWriter, r *http.Request, protocol string) (*Conn, error) {
	if r.Method != http.MethodGet || !headerToken(r.Header, "Connection", "upgrade") ||
		!headerToken(r.Header, "Upgrade", "websocket") || r.Header.Get("Sec-WebSocket-Version") != "13" ||
		!headerToken(r.Header, "Sec-WebSocket-Protocol", protocol) {
		return nil, ErrHandshake
	}
	key := strings.TrimSpace(r.Header.Get("Sec-WebSocket-Key"))
	decoded, err := base64.StdEncoding.DecodeString(key)
	if err != nil || len(decoded) != 16 {
		return nil, ErrHandshake
	}
	hijacker, ok := w.(http.Hijacker)
	if !ok {
		return nil, ErrHandshake
	}
	network, buffered, err := hijacker.Hijack()
	if err != nil {
		return nil, err
	}
	digest := sha1.Sum([]byte(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	response := "HTTP/1.1 101 Switching Protocols\r\n" +
		"Upgrade: websocket\r\nConnection: Upgrade\r\n" +
		"Sec-WebSocket-Accept: " + base64.StdEncoding.EncodeToString(digest[:]) + "\r\n" +
		"Sec-WebSocket-Protocol: " + protocol + "\r\n\r\n"
	if err := network.SetWriteDeadline(time.Now().Add(writeTimeout)); err != nil {
		network.Close()
		return nil, err
	}
	if _, err := buffered.WriteString(response); err != nil {
		network.Close()
		return nil, err
	}
	if err := buffered.Flush(); err != nil {
		network.Close()
		return nil, err
	}
	if err := network.SetWriteDeadline(time.Time{}); err != nil {
		network.Close()
		return nil, err
	}
	return &Conn{conn: network, reader: buffered.Reader}, nil
}

func headerToken(header http.Header, name, expected string) bool {
	for _, value := range header.Values(name) {
		for _, token := range strings.Split(value, ",") {
			if strings.EqualFold(strings.TrimSpace(token), expected) {
				return true
			}
		}
	}
	return false
}

// SetReadDeadline sets the deadline for subsequent frame reads.
func (c *Conn) SetReadDeadline(deadline time.Time) error {
	return c.conn.SetReadDeadline(deadline)
}

// ReadMessage returns one complete text or binary message and handles control frames.
func (c *Conn) ReadMessage(limit int64) (byte, []byte, error) {
	var messageOpcode byte
	var message []byte
	for {
		fin, opcode, payload, err := c.readFrame(limit - int64(len(message)))
		if err != nil {
			return 0, nil, err
		}
		switch opcode {
		case PingMessage:
			if err := c.WriteMessage(PongMessage, payload); err != nil {
				return 0, nil, err
			}
			continue
		case PongMessage:
			continue
		case CloseMessage:
			if len(payload) == 1 {
				return 0, nil, &ProtocolError{Code: 1002, Message: "invalid close payload"}
			}
			closeErr := &CloseError{Code: 1000}
			if len(payload) >= 2 {
				closeErr.Code = int(binary.BigEndian.Uint16(payload[:2]))
				closeErr.Reason = string(payload[2:])
				if !utf8.Valid(payload[2:]) {
					return 0, nil, &ProtocolError{Code: 1007, Message: "close reason is not UTF-8"}
				}
			}
			return 0, nil, closeErr
		case TextMessage, BinaryMessage:
			if messageOpcode != 0 {
				return 0, nil, &ProtocolError{Code: 1002, Message: "new message during fragmented message"}
			}
			messageOpcode = opcode
			message = append(message, payload...)
		case 0:
			if messageOpcode == 0 {
				return 0, nil, &ProtocolError{Code: 1002, Message: "unexpected continuation frame"}
			}
			message = append(message, payload...)
		default:
			return 0, nil, &ProtocolError{Code: 1002, Message: "unsupported opcode"}
		}
		if fin {
			if messageOpcode == TextMessage && !utf8.Valid(message) {
				return 0, nil, &ProtocolError{Code: 1007, Message: "text message is not UTF-8"}
			}
			return messageOpcode, message, nil
		}
	}
}

func (c *Conn) readFrame(remaining int64) (bool, byte, []byte, error) {
	var header [2]byte
	if _, err := io.ReadFull(c.reader, header[:]); err != nil {
		return false, 0, nil, err
	}
	first, second := header[0], header[1]
	fin, opcode := first&0x80 != 0, first&0x0f
	if first&0x70 != 0 || second&0x80 == 0 {
		return false, 0, nil, &ProtocolError{Code: 1002, Message: "invalid frame flags or unmasked client frame"}
	}
	control := opcode&0x08 != 0
	if control && (!fin || second&0x7f > 125) {
		return false, 0, nil, &ProtocolError{Code: 1002, Message: "invalid control frame"}
	}
	length := uint64(second & 0x7f)
	if length == 126 {
		var extended uint16
		if err := binary.Read(c.reader, binary.BigEndian, &extended); err != nil {
			return false, 0, nil, err
		}
		if extended < 126 {
			return false, 0, nil, &ProtocolError{Code: 1002, Message: "non-minimal frame length"}
		}
		length = uint64(extended)
	} else if length == 127 {
		if err := binary.Read(c.reader, binary.BigEndian, &length); err != nil {
			return false, 0, nil, err
		}
		if length&(uint64(1)<<63) != 0 || length < 65536 {
			return false, 0, nil, &ProtocolError{Code: 1002, Message: "invalid 64-bit frame length"}
		}
	}
	if length > uint64(remaining) {
		return false, 0, nil, &ProtocolError{Code: 1009, Message: "message exceeds size limit"}
	}
	var mask [4]byte
	if _, err := io.ReadFull(c.reader, mask[:]); err != nil {
		return false, 0, nil, err
	}
	payload := make([]byte, int(length))
	if _, err := io.ReadFull(c.reader, payload); err != nil {
		return false, 0, nil, err
	}
	for index := range payload {
		payload[index] ^= mask[index%4]
	}
	return fin, opcode, payload, nil
}

// WriteMessage writes one unfragmented server message with a ten-second deadline.
func (c *Conn) WriteMessage(opcode byte, payload []byte) error {
	if opcode&0x08 != 0 && len(payload) > 125 {
		return errors.New("control payload exceeds 125 bytes")
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if err := c.conn.SetWriteDeadline(time.Now().Add(writeTimeout)); err != nil {
		return err
	}
	header := make([]byte, 0, 10)
	header = append(header, 0x80|opcode)
	switch length := len(payload); {
	case length < 126:
		header = append(header, byte(length))
	case length <= 65535:
		header = append(header, 126, byte(length>>8), byte(length))
	default:
		header = append(header, 127)
		var extended [8]byte
		binary.BigEndian.PutUint64(extended[:], uint64(length))
		header = append(header, extended[:]...)
	}
	if err := writeAll(c.conn, header); err != nil {
		return err
	}
	return writeAll(c.conn, payload)
}

func writeAll(writer io.Writer, data []byte) error {
	for len(data) > 0 {
		written, err := writer.Write(data)
		if err != nil {
			return err
		}
		if written == 0 {
			return io.ErrUnexpectedEOF
		}
		data = data[written:]
	}
	return nil
}

// Close sends an application close frame.
func (c *Conn) Close(code int, reason string) error {
	if len(reason) > 123 {
		reason = fmt.Sprintf("%.123s", reason)
	}
	payload := make([]byte, 2+len(reason))
	binary.BigEndian.PutUint16(payload[:2], uint16(code))
	copy(payload[2:], reason)
	return c.WriteMessage(CloseMessage, payload)
}

// CloseNetwork closes the underlying network connection.
func (c *Conn) CloseNetwork() error { return c.conn.Close() }
