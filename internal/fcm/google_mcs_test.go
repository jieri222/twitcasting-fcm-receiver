package fcm

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protowire"
)

func readTestMCS(reader *bufio.Reader, first bool) (byte, []byte, error) {
	if first {
		v, err := reader.ReadByte()
		if err != nil {
			return 0, nil, err
		}
		if v != 41 {
			return 0, nil, fmt.Errorf("wrong first version %d", v)
		}
	}
	tag, err := reader.ReadByte()
	if err != nil {
		return 0, nil, err
	}
	b, err := readMCSBody(reader)
	return tag, b, err
}
func sendTestMCS(conn net.Conn, tag byte, body []byte, first bool) error {
	var frame []byte
	if first {
		frame = append(frame, 41)
	}
	frame = append(frame, tag)
	frame = binary.AppendUvarint(frame, uint64(len(body)))
	frame = append(frame, body...)
	_, err := conn.Write(frame)
	return err
}
func testMCSData(id string) []byte {
	return wireBytes(wireString(nil, 9, id), 21, []byte("ciphertext"))
}

func TestMCSDurableDeliveryBeforeAckAndDuplicateSuppression(t *testing.T) {
	local, server := net.Pipe()
	defer server.Close()
	server.SetDeadline(time.Now().Add(3 * time.Second))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	events := make(chan string, 10)
	done := make(chan error, 1)
	go func() {
		done <- runMCS(ctx, local, googleRecord{AndroidID: 123, SecurityToken: 456, PersistentIDs: []string{"old"}}, mcsCallbacks{
			login:    func() error { events <- "login"; return nil },
			message:  func(m mcsMessage) error { events <- "delivered:" + m.id; return nil },
			remember: func(id string) error { events <- "persisted:" + id; return nil },
		}, mcsOptions{})
	}()
	reader := bufio.NewReader(server)
	tag, body, err := readTestMCS(reader, true)
	if err != nil || tag != 2 {
		t.Fatalf("login %d %v", tag, err)
	}
	fields, err := wireFields(body)
	if err != nil {
		t.Fatal(err)
	}
	advertised := false
	for _, f := range fields {
		if f.number == 10 && string(f.data) == "old" {
			advertised = true
		}
	}
	if !advertised {
		t.Fatal("missing persistent ID on login")
	}
	if err = sendTestMCS(server, 3, []byte{0x0a, 0x00}, true); err != nil {
		t.Fatal(err)
	}
	if <-events != "login" {
		t.Fatal("login callback missing")
	}
	for _, id := range []string{"old", "new", "new"} {
		if err = sendTestMCS(server, 8, testMCSData(id), false); err != nil {
			t.Fatal(err)
		}
		tag, _, err = readTestMCS(reader, false)
		if err != nil || tag != 7 {
			t.Fatalf("ACK %d %v", tag, err)
		}
		if id == "new" && len(events) > 0 {
			if <-events != "delivered:new" || <-events != "persisted:new" {
				t.Fatal("ACK preceded delivery or persistence")
			}
		}
	}
	select {
	case event := <-events:
		t.Fatalf("duplicate delivered: %s", event)
	default:
	}
	if err = sendTestMCS(server, 0, nil, false); err != nil {
		t.Fatal(err)
	}
	tag, body, err = readTestMCS(reader, false)
	if err != nil || tag != 1 {
		t.Fatalf("heartbeat ack %d %v", tag, err)
	}
	fields, err = wireFields(body)
	if err != nil {
		t.Fatal(err)
	}
	if len(fields) != 1 || fields[0].number != 2 || fields[0].value != 5 {
		t.Fatalf("wrong cumulative ACK: %v", fields)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("MCS did not stop")
	}
}

func TestMCSFailureDoesNotAckOrRemember(t *testing.T) {
	for _, mode := range []string{"delivery", "persistence"} {
		t.Run(mode, func(t *testing.T) {
			local, server := net.Pipe()
			defer server.Close()
			server.SetDeadline(time.Now().Add(time.Second))
			expected := errors.New("disk full")
			remembered := make(chan bool, 1)
			done := make(chan error, 1)
			go func() {
				done <- runMCS(context.Background(), local, googleRecord{AndroidID: 1, SecurityToken: 2}, mcsCallbacks{
					message: func(m mcsMessage) error {
						if mode == "delivery" {
							return expected
						}
						return nil
					},
					remember: func(string) error { remembered <- true; return expected },
				}, mcsOptions{})
			}()
			reader := bufio.NewReader(server)
			if _, _, err := readTestMCS(reader, true); err != nil {
				t.Fatal(err)
			}
			if err := sendTestMCS(server, 3, []byte{0x0a, 0x00}, true); err != nil {
				t.Fatal(err)
			}
			if err := sendTestMCS(server, 8, testMCSData("id"), false); err != nil {
				t.Fatal(err)
			}
			if tag, _, err := readTestMCS(reader, false); err == nil {
				t.Fatalf("unexpected ACK tag %d", tag)
			}
			if err := <-done; !errors.Is(err, expected) {
				t.Fatalf("error %v", err)
			}
			if mode == "delivery" && len(remembered) > 0 {
				t.Fatal("failed delivery was marked received")
			}
		})
	}
}

func TestMCSCancellationInterruptsLogin(t *testing.T) {
	local, server := net.Pipe()
	defer server.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- runMCS(ctx, local, googleRecord{AndroidID: 1, SecurityToken: 2}, mcsCallbacks{}, mcsOptions{})
	}()
	reader := bufio.NewReader(server)
	if _, _, err := readTestMCS(reader, true); err != nil {
		t.Fatal(err)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("cancellation did not interrupt login")
	}
}

func TestMCSHeartbeatTimeoutAndPartialFrame(t *testing.T) {
	for _, partial := range []bool{false, true} {
		t.Run(fmt.Sprint(partial), func(t *testing.T) {
			local, server := net.Pipe()
			defer server.Close()
			server.SetDeadline(time.Now().Add(time.Second))
			done := make(chan error, 1)
			go func() {
				done <- runMCS(context.Background(), local, googleRecord{AndroidID: 1, SecurityToken: 2}, mcsCallbacks{}, mcsOptions{heartbeat: 20 * time.Millisecond, ackTimeout: 20 * time.Millisecond})
			}()
			reader := bufio.NewReader(server)
			if _, _, err := readTestMCS(reader, true); err != nil {
				t.Fatal(err)
			}
			if err := sendTestMCS(server, 3, []byte{0x0a, 0x00}, true); err != nil {
				t.Fatal(err)
			}
			if partial {
				// Header announces 8 bytes but supplies only one. No idle ping may
				// reinterpret the rest as a new packet after timing out.
				if _, err := server.Write([]byte{8, 8, 0x4a}); err != nil {
					t.Fatal(err)
				}
			} else {
				tag, _, err := readTestMCS(reader, false)
				if err != nil || tag != 0 {
					t.Fatalf("missing heartbeat: %d %v", tag, err)
				}
			}
			select {
			case err := <-done:
				if err == nil {
					t.Fatal("missing timeout")
				}
			case <-time.After(time.Second):
				t.Fatal("MCS did not time out")
			}
		})
	}
}

func TestMCSRejectsAuthAndOversizedFrames(t *testing.T) {
	for _, mode := range []string{"auth", "oversized", "malformed"} {
		t.Run(mode, func(t *testing.T) {
			local, server := net.Pipe()
			defer server.Close()
			server.SetDeadline(time.Now().Add(time.Second))
			done := make(chan error, 1)
			go func() {
				done <- runMCS(context.Background(), local, googleRecord{AndroidID: 1, SecurityToken: 2}, mcsCallbacks{}, mcsOptions{})
			}()
			reader := bufio.NewReader(server)
			if _, _, err := readTestMCS(reader, true); err != nil {
				t.Fatal(err)
			}
			if mode == "auth" {
				body := wireBytes([]byte{0x0a, 0x00}, 3, wireInt(nil, 1, 401))
				if err := sendTestMCS(server, 3, body, true); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := sendTestMCS(server, 3, []byte{0x0a, 0x00}, true); err != nil {
					t.Fatal(err)
				}
				if mode == "oversized" {
					server.Write(binary.AppendUvarint([]byte{8}, (1<<20)+1))
				} else {
					sendTestMCS(server, 8, []byte{0xff}, false)
				}
			}
			err := <-done
			if err == nil {
				t.Fatal("invalid frame accepted")
			}
			if mode == "auth" && !errors.Is(err, errGoogleAuthentication) {
				t.Fatal("authentication not distinguished")
			}
		})
	}
}

func TestMCSMessageHeadersAndAckFormat(t *testing.T) {
	attrs := wireString(wireString(nil, 1, "crypto-key"), 2, "dh=key")
	body := wireBytes(wireBytes(wireString(nil, 9, "pid"), 7, attrs), 21, []byte{1, 2, 3})
	m, err := decodeMCSMessage(body)
	if err != nil {
		t.Fatal(err)
	}
	if m.id != "pid" || m.headers["crypto-key"] != "dh=key" || len(m.body) != 3 {
		t.Fatal("message fields lost")
	}
	// IqStanza SET=1, empty required id, extension 12, SelectiveAck.id="pid".
	want := []byte{0x10, 0x01, 0x1a, 0x00, 0x3a, 0x09, 0x08, 0x0c, 0x12, 0x05, 0x0a, 0x03, 'p', 'i', 'd'}
	got := mcsAck("pid")
	if string(got) != string(want) {
		t.Fatalf("ACK bytes %x", got)
	}
	if _, err := decodeMCSMessage(wireBytes(nil, 21, nil)); err == nil {
		t.Fatal("missing persistent ID accepted")
	}
	if _, err := wireFields([]byte{byte(protowire.EndGroupType)}); err == nil {
		t.Fatal("malformed protobuf accepted")
	}
}
