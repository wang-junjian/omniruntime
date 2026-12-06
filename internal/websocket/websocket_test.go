package websocket

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"testing"
)

func TestConnReadsMaskedFragmentedText(t *testing.T) {
	server, client := net.Pipe()
	defer server.Close()
	defer client.Close()
	conn := &Conn{conn: server, reader: bufio.NewReader(server)}
	writeDone := make(chan error, 1)
	go func() {
		if err := writeTestFrame(client, false, TextMessage, true, []byte("流")); err != nil {
			writeDone <- err
			return
		}
		writeDone <- writeTestFrame(client, true, 0, true, []byte("式"))
	}()
	opcode, payload, err := conn.ReadMessage(1024)
	if err != nil {
		t.Fatal(err)
	}
	if opcode != TextMessage || string(payload) != "流式" {
		t.Fatalf("message opcode=%d payload=%q", opcode, payload)
	}
	if err := <-writeDone; err != nil {
		t.Fatal(err)
	}
}

func TestConnRepliesToPingWhileReading(t *testing.T) {
	server, client := net.Pipe()
	defer server.Close()
	defer client.Close()
	conn := &Conn{conn: server, reader: bufio.NewReader(server)}
	clientDone := make(chan error, 1)
	go func() {
		if err := writeTestFrame(client, true, PingMessage, true, []byte("probe")); err != nil {
			clientDone <- err
			return
		}
		opcode, payload, err := readTestFrame(client)
		if err != nil || opcode != PongMessage || string(payload) != "probe" {
			clientDone <- errors.New("invalid pong")
			return
		}
		clientDone <- writeTestFrame(client, true, TextMessage, true, []byte("done"))
	}()
	_, payload, err := conn.ReadMessage(1024)
	if err != nil || string(payload) != "done" {
		t.Fatalf("ReadMessage payload=%q err=%v", payload, err)
	}
	if err := <-clientDone; err != nil {
		t.Fatal(err)
	}
}

func TestConnRejectsUnmaskedAndOversizedMessages(t *testing.T) {
	for _, test := range []struct {
		name    string
		masked  bool
		payload []byte
		limit   int64
		code    int
	}{
		{name: "unmasked", masked: false, payload: []byte("bad"), limit: 1024, code: 1002},
		{name: "oversized", masked: true, payload: []byte("bad"), limit: 2, code: 1009},
	} {
		t.Run(test.name, func(t *testing.T) {
			server, client := net.Pipe()
			conn := &Conn{conn: server, reader: bufio.NewReader(server)}
			go func() {
				_ = writeTestFrame(client, true, TextMessage, test.masked, test.payload)
			}()
			_, _, err := conn.ReadMessage(test.limit)
			var protocolErr *ProtocolError
			if !errors.As(err, &protocolErr) || protocolErr.Code != test.code {
				t.Fatalf("error = %v, want protocol code %d", err, test.code)
			}
			server.Close()
			client.Close()
		})
	}
}

func TestConnWritesExtendedLengthWithoutMask(t *testing.T) {
	server, client := net.Pipe()
	defer server.Close()
	defer client.Close()
	conn := &Conn{conn: server, reader: bufio.NewReader(server)}
	payload := bytes.Repeat([]byte("x"), 70000)
	writeDone := make(chan error, 1)
	go func() { writeDone <- conn.WriteMessage(BinaryMessage, payload) }()
	opcode, actual, err := readTestFrame(client)
	if err != nil {
		t.Fatal(err)
	}
	if opcode != BinaryMessage || !bytes.Equal(actual, payload) {
		t.Fatalf("message opcode=%d bytes=%d", opcode, len(actual))
	}
	if err := <-writeDone; err != nil {
		t.Fatal(err)
	}
}

func writeTestFrame(writer io.Writer, fin bool, opcode byte, masked bool, payload []byte) error {
	first := opcode
	if fin {
		first |= 0x80
	}
	var frame bytes.Buffer
	frame.WriteByte(first)
	maskBit := byte(0)
	if masked {
		maskBit = 0x80
	}
	switch length := len(payload); {
	case length < 126:
		frame.WriteByte(maskBit | byte(length))
	case length <= 65535:
		frame.WriteByte(maskBit | 126)
		_ = binary.Write(&frame, binary.BigEndian, uint16(length))
	default:
		frame.WriteByte(maskBit | 127)
		_ = binary.Write(&frame, binary.BigEndian, uint64(length))
	}
	mask := [4]byte{1, 2, 3, 4}
	if masked {
		frame.Write(mask[:])
		for index := range payload {
			payload[index] ^= mask[index%4]
		}
	}
	frame.Write(payload)
	_, err := frame.WriteTo(writer)
	return err
}

func readTestFrame(reader io.Reader) (byte, []byte, error) {
	var header [2]byte
	if _, err := io.ReadFull(reader, header[:]); err != nil {
		return 0, nil, err
	}
	if header[1]&0x80 != 0 {
		return 0, nil, errors.New("server frame is masked")
	}
	length := uint64(header[1] & 0x7f)
	if length == 126 {
		var extended uint16
		if err := binary.Read(reader, binary.BigEndian, &extended); err != nil {
			return 0, nil, err
		}
		length = uint64(extended)
	} else if length == 127 {
		if err := binary.Read(reader, binary.BigEndian, &length); err != nil {
			return 0, nil, err
		}
	}
	payload := make([]byte, int(length))
	_, err := io.ReadFull(reader, payload)
	return header[0] & 0x0f, payload, err
}
