package fcm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"time"

	"google.golang.org/protobuf/encoding/protowire"
)

var errGoogleAuthentication = errors.New("Google MCS device authentication rejected")

type mcsMessage struct {
	id      string
	headers map[string]string
	body    []byte
}
type mcsOptions struct{ heartbeat, ackTimeout, handshake time.Duration }

type mcsCallbacks struct {
	login    func() error
	message  func(mcsMessage) error
	remember func(string) error
}

func mcsLogin(identity googleRecord) []byte {
	id := strconv.FormatUint(identity.AndroidID, 10)
	b := wireString(nil, 1, googleChromeVersion)
	b = wireString(b, 2, "mcs.android.com")
	b = wireString(b, 3, id)
	b = wireString(b, 4, id)
	b = wireString(b, 5, strconv.FormatUint(identity.SecurityToken, 10))
	b = wireString(b, 6, fmt.Sprintf("android-%x", identity.AndroidID))
	setting := wireString(nil, 1, "new_vc")
	setting = wireString(setting, 2, "1")
	b = wireBytes(b, 8, setting)
	for _, pid := range identity.PersistentIDs {
		b = wireString(b, 10, pid)
	}
	b = wireInt(b, 12, 0)
	b = wireInt(b, 14, 1)
	b = wireInt(b, 16, 2)
	b = wireInt(b, 17, 1)
	return b
}

func mcsAck(id string) []byte {
	// IqStanza SET, required empty id, selective-ack extension 12.
	extension := wireInt(nil, 1, 12)
	extension = wireBytes(extension, 2, wireString(nil, 1, id))
	b := wireInt(nil, 2, 1)
	b = wireString(b, 3, "")
	return wireBytes(b, 7, extension)
}

func writeMCS(conn net.Conn, tag byte, body []byte, first bool) error {
	if err := conn.SetWriteDeadline(time.Now().Add(10 * time.Second)); err != nil {
		return err
	}
	var frame []byte
	if first {
		frame = append(frame, 41)
	}
	frame = append(frame, tag)
	frame = binary.AppendUvarint(frame, uint64(len(body)))
	frame = append(frame, body...)
	_, err := io.Copy(conn, bytes.NewReader(frame))
	return err
}

func readMCSBody(reader *bufio.Reader) ([]byte, error) {
	size, err := binary.ReadUvarint(reader)
	if err != nil {
		return nil, err
	}
	if size > 1<<20 {
		return nil, fmt.Errorf("MCS stanza exceeds 1 MiB")
	}
	b := make([]byte, int(size))
	_, err = io.ReadFull(reader, b)
	return b, err
}

func decodeMCSMessage(body []byte) (mcsMessage, error) {
	m := mcsMessage{headers: make(map[string]string)}
	fields, err := wireFields(body)
	if err != nil {
		return m, err
	}
	for _, f := range fields {
		if f.kind != protowire.BytesType {
			continue
		}
		switch f.number {
		case 9:
			m.id = string(f.data)
		case 21:
			m.body = f.data
		case 7:
			attrs, err := wireFields(f.data)
			if err != nil {
				return m, err
			}
			var key, value string
			for _, a := range attrs {
				if a.kind == protowire.BytesType {
					if a.number == 1 {
						key = string(a.data)
					}
					if a.number == 2 {
						value = string(a.data)
					}
				}
			}
			if key != "" {
				m.headers[key] = value
			}
		}
	}
	if m.id == "" {
		return m, fmt.Errorf("MCS notification is missing persistent ID")
	}
	return m, nil
}

// One goroutine owns reads and writes. In particular, heartbeat cumulative ACKs
// cannot race ahead of decryption, durable enqueue or persistence of an ID.
func runMCS(ctx context.Context, conn net.Conn, identity googleRecord, cb mcsCallbacks, options mcsOptions) error {
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	if options.handshake <= 0 {
		options.handshake = 30 * time.Second
	}
	if options.heartbeat <= 0 {
		options.heartbeat = time.Minute
	}
	if options.ackTimeout <= 0 {
		options.ackTimeout = 15 * time.Second
	}
	if err := conn.SetReadDeadline(time.Now().Add(options.handshake)); err != nil {
		return err
	}
	if err := writeMCS(conn, 2, mcsLogin(identity), true); err != nil {
		return err
	}
	reader := bufio.NewReader(conn)
	version, err := reader.ReadByte()
	if err != nil {
		return err
	}
	if version != 41 && version != 38 {
		return fmt.Errorf("unsupported MCS version %d", version)
	}
	tag, err := reader.ReadByte()
	if err != nil {
		return err
	}
	if tag != 3 {
		return fmt.Errorf("expected MCS login response")
	}
	body, err := readMCSBody(reader)
	if err != nil {
		return err
	}
	fields, err := wireFields(body)
	if err != nil {
		return err
	}
	validLogin := false
	for _, f := range fields {
		if f.number == 1 && f.kind == protowire.BytesType {
			validLogin = true
		}
		if f.number == 3 {
			details, err := wireFields(f.data)
			if err != nil {
				return err
			}
			for _, detail := range details {
				if detail.number == 1 && (detail.value == 401 || detail.value == 403) {
					return errGoogleAuthentication
				}
			}
			return fmt.Errorf("Google MCS login failed")
		}
	}
	if !validLogin {
		return fmt.Errorf("invalid MCS login response")
	}
	if cb.login != nil {
		if err := cb.login(); err != nil {
			return err
		}
	}
	seen := make(map[string]bool, len(identity.PersistentIDs))
	for _, id := range identity.PersistentIDs {
		seen[id] = true
	}
	recent := append([]string(nil), identity.PersistentIDs...)
	var processed uint64 = 1 // LoginResponse counts toward the cumulative stream ID.
	awaitingHeartbeat := false
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		wait := options.heartbeat
		if awaitingHeartbeat {
			wait = options.ackTimeout
		}
		if err := conn.SetReadDeadline(time.Now().Add(wait)); err != nil {
			return err
		}
		tag, err := reader.ReadByte()
		if err != nil {
			var timeout net.Error
			if errors.As(err, &timeout) && timeout.Timeout() && !awaitingHeartbeat {
				if err := writeMCS(conn, 0, wireInt(nil, 2, processed), false); err != nil {
					return err
				}
				awaitingHeartbeat = true
				continue
			}
			return err
		}
		// An incomplete stanza times out the entire session; its partial bytes are
		// never mistaken for the next frame after an idle heartbeat.
		body, err := readMCSBody(reader)
		if err != nil {
			return err
		}
		awaitingHeartbeat = false
		switch tag {
		case 4, 10:
			return fmt.Errorf("Google MCS closed the session (tag %d)", tag)
		case 8:
			message, err := decodeMCSMessage(body)
			if err != nil {
				return err
			}
			if !seen[message.id] {
				if err := cb.message(message); err != nil {
					return err
				}
				if err := cb.remember(message.id); err != nil {
					return err
				}
				seen[message.id] = true
				recent = append(recent, message.id)
				if len(recent) > 256 {
					delete(seen, recent[0])
					recent = recent[1:]
				}
			}
			if err := writeMCS(conn, 7, mcsAck(message.id), false); err != nil {
				return err
			}
		}
		processed++
		if tag == 0 {
			if err := writeMCS(conn, 1, wireInt(nil, 2, processed), false); err != nil {
				return err
			}
		}
	}
}
