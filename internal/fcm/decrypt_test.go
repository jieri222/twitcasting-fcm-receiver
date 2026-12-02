package fcm

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"strings"
	"testing"
)

func TestDecryptAES128GCM(t *testing.T) {
	uaPriv, asPriv, auth := testPushKeys(t)
	want := []byte("notification payload spanning more than one encrypted record")
	body := encryptAES128GCMForTest(t, want, uaPriv, asPriv, auth, 48)

	got, err := decrypt(body, uaPriv, auth)
	if err != nil {
		t.Fatalf("decrypt() error = %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("decrypt() = %q, want %q", got, want)
	}
}

func TestDecryptAES128GCMRejectsMalformedAndTamperedData(t *testing.T) {
	uaPriv, asPriv, auth := testPushKeys(t)
	valid := encryptAES128GCMForTest(t, []byte("payload"), uaPriv, asPriv, auth, 4096)
	badDelimiter := encryptAES128GCMForTest(t, []byte("payload"), uaPriv, asPriv, auth, 4096, 1)

	tests := []struct {
		name string
		body []byte
		auth []byte
	}{
		{name: "short header", body: []byte{1, 2, 3}, auth: auth},
		{name: "tampered ciphertext", body: append([]byte(nil), valid...), auth: auth},
		{name: "wrong authentication secret", body: valid, auth: bytes.Repeat([]byte{0xff}, 16)},
		{name: "invalid record delimiter", body: badDelimiter, auth: auth},
	}
	tests[1].body[len(tests[1].body)-1] ^= 1

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := decrypt(tt.body, uaPriv, tt.auth); err == nil {
				t.Fatal("decrypt() error = nil, want malformed data error")
			}
		})
	}
}

func TestDecryptLegacyAESGCM(t *testing.T) {
	uaPriv, asPriv, auth := testPushKeys(t)
	want := []byte("legacy notification payload")
	ciphertext, headers := encryptLegacyAESGCMForTest(t, want, uaPriv, asPriv, auth)

	got, err := decryptAESGCM(ciphertext, headers, uaPriv, auth)
	if err != nil {
		t.Fatalf("decryptAESGCM() error = %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("decryptAESGCM() = %q, want %q", got, want)
	}
}

func TestDecryptLegacyAESGCMRejectsMalformedAndTamperedData(t *testing.T) {
	uaPriv, asPriv, auth := testPushKeys(t)
	valid, headers := encryptLegacyAESGCMForTest(t, []byte("payload"), uaPriv, asPriv, auth)
	tampered := append([]byte(nil), valid...)
	tampered[len(tampered)-1] ^= 1

	tests := []struct {
		name    string
		data    []byte
		headers map[string]string
		auth    []byte
	}{
		{name: "short ciphertext", data: make([]byte, 17), headers: headers, auth: auth},
		{name: "missing sender key", data: valid, headers: map[string]string{"encryption": headers["encryption"]}, auth: auth},
		{name: "wrong salt length", data: valid, headers: map[string]string{"crypto_key": headers["crypto_key"], "encryption": "salt=" + b64.EncodeToString([]byte("short"))}, auth: auth},
		{name: "tampered ciphertext", data: tampered, headers: headers, auth: auth},
		{name: "wrong authentication secret", data: valid, headers: headers, auth: bytes.Repeat([]byte{0xff}, 16)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := decryptAESGCM(tt.data, tt.headers, uaPriv, tt.auth); err == nil {
				t.Fatal("decryptAESGCM() error = nil, want malformed data error")
			}
		})
	}
}

func testPushKeys(t *testing.T) (*ecdh.PrivateKey, *ecdh.PrivateKey, []byte) {
	t.Helper()
	uaBytes := make([]byte, 32)
	uaBytes[len(uaBytes)-1] = 1
	asBytes := make([]byte, 32)
	asBytes[len(asBytes)-1] = 2
	uaPriv, err := ecdh.P256().NewPrivateKey(uaBytes)
	if err != nil {
		t.Fatalf("create receiver key: %v", err)
	}
	asPriv, err := ecdh.P256().NewPrivateKey(asBytes)
	if err != nil {
		t.Fatalf("create sender key: %v", err)
	}
	auth := []byte("0123456789abcdef")
	return uaPriv, asPriv, auth
}

func encryptAES128GCMForTest(t *testing.T, plaintext []byte, uaPriv, asPriv *ecdh.PrivateKey, auth []byte, recordSize uint32, finalDelimiter ...byte) []byte {
	t.Helper()
	salt := []byte("0123456789abcdef")
	secret, err := asPriv.ECDH(uaPriv.PublicKey())
	if err != nil {
		t.Fatalf("derive shared secret: %v", err)
	}
	prkKey, err := hkdf.Extract(sha256.New, secret, auth)
	if err != nil {
		t.Fatal(err)
	}
	keyInfo := append([]byte("WebPush: info\x00"), uaPriv.PublicKey().Bytes()...)
	keyInfo = append(keyInfo, asPriv.PublicKey().Bytes()...)
	ikm := mustExpand(t, prkKey, string(keyInfo), 32)
	prk, err := hkdf.Extract(sha256.New, ikm, salt)
	if err != nil {
		t.Fatal(err)
	}
	cek := mustExpand(t, prk, "Content-Encoding: aes128gcm\x00", 16)
	nonceBase := mustExpand(t, prk, "Content-Encoding: nonce\x00", 12)
	block, err := aes.NewCipher(cek)
	if err != nil {
		t.Fatal(err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}

	var encrypted []byte
	chunkCapacity := int(recordSize) - gcm.Overhead() - 1
	delimiter := byte(2)
	if len(finalDelimiter) > 0 {
		delimiter = finalDelimiter[0]
	}
	for offset, sequence := 0, uint64(0); offset < len(plaintext); sequence++ {
		end := offset + chunkCapacity
		last := end >= len(plaintext)
		if last {
			end = len(plaintext)
		}
		record := append([]byte(nil), plaintext[offset:end]...)
		if last {
			record = append(record, delimiter)
		} else {
			record = append(record, 1)
		}
		nonce := pushNonce(nonceBase, sequence)
		encrypted = append(encrypted, gcm.Seal(nil, nonce, record, nil)...)
		offset = end
	}

	body := append([]byte(nil), salt...)
	var rs [4]byte
	binary.BigEndian.PutUint32(rs[:], recordSize)
	body = append(body, rs[:]...)
	keyID := asPriv.PublicKey().Bytes()
	body = append(body, byte(len(keyID)))
	body = append(body, keyID...)
	return append(body, encrypted...)
}

func encryptLegacyAESGCMForTest(t *testing.T, plaintext []byte, uaPriv, asPriv *ecdh.PrivateKey, auth []byte) ([]byte, map[string]string) {
	t.Helper()
	salt := []byte("fedcba9876543210")
	secret, err := asPriv.ECDH(uaPriv.PublicKey())
	if err != nil {
		t.Fatalf("derive shared secret: %v", err)
	}
	prkKey, err := hkdf.Extract(sha256.New, secret, auth)
	if err != nil {
		t.Fatal(err)
	}
	ikm := mustExpand(t, prkKey, "Content-Encoding: auth\x00", 32)
	prk, err := hkdf.Extract(sha256.New, ikm, salt)
	if err != nil {
		t.Fatal(err)
	}
	uaPub := uaPriv.PublicKey().Bytes()
	asPub := asPriv.PublicKey().Bytes()
	context := append([]byte("P-256\x00"), byte(len(uaPub)>>8), byte(len(uaPub)))
	context = append(context, uaPub...)
	context = append(context, byte(len(asPub)>>8), byte(len(asPub)))
	context = append(context, asPub...)
	cekInfo := append([]byte("Content-Encoding: aesgcm\x00"), context...)
	nonceInfo := append([]byte("Content-Encoding: nonce\x00"), context...)
	cek := mustExpand(t, prk, string(cekInfo), 16)
	nonce := mustExpand(t, prk, string(nonceInfo), 12)
	block, err := aes.NewCipher(cek)
	if err != nil {
		t.Fatal(err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	plain := []byte{0, 3, 0, 0, 0}
	plain = append(plain, plaintext...)
	ciphertext := gcm.Seal(nil, nonce, plain, nil)
	headers := map[string]string{
		"crypto_key": "dh=" + b64.EncodeToString(asPub),
		"encryption": "salt=" + b64.EncodeToString(salt),
	}
	return ciphertext, headers
}

func mustExpand(t *testing.T, secret []byte, info string, length int) []byte {
	t.Helper()
	out, err := hkdf.Expand(sha256.New, secret, info, length)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func pushNonce(base []byte, sequence uint64) []byte {
	nonce := bytes.Clone(base)
	var counter [8]byte
	binary.BigEndian.PutUint64(counter[:], sequence)
	for i := range counter {
		nonce[4+i] ^= counter[i]
	}
	return nonce
}

// Published ciphertext, not produced by our encryption helper:
// https://www.rfc-editor.org/rfc/rfc8291.html#section-5
func TestDecryptRFC8291Vector(t *testing.T) {
	decode := func(s string) []byte {
		t.Helper()
		b, err := b64.DecodeString(s)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	private, err := ecdh.P256().NewPrivateKey(decode("q1dXpw3UpT5VOmu_cf_v6ih07Aems3njxI-JWgLcM94"))
	if err != nil {
		t.Fatal(err)
	}
	body := decode("DGv6ra1nlYgDCS1FRnbzlwAAEABBBP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27ml" +
		"mlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A_yl95bQpu6cVPT" +
		"pK4Mqgkf1CXztLVBSt2Ks3oZwbuwXPXLWyouBWLVWGNWQexSgSxsj_Qulcy4a-fN")
	plain, err := decrypt(body, private, decode("BTBZMqHH6r4Tts7J_aSIgg"))
	if err != nil {
		t.Fatal(err)
	}
	if string(plain) != "When I grow up, I want to be a watermelon" {
		t.Fatalf("unexpected RFC plaintext %q", plain)
	}
}

func TestDecryptLegacyAESGCMHeaderEncodingVariants(t *testing.T) {
	private, sender, auth := testPushKeys(t)
	want := []byte("queued notification after restart")
	encrypted, original := encryptLegacyAESGCMForTest(t, want, private, sender, auth)
	for _, test := range []struct {
		name        string
		encoding    *base64.Encoding
		padSaltOnly bool
		quoted      bool
	}{
		{name: "raw URL", encoding: base64.RawURLEncoding},
		{name: "padded salt only", encoding: base64.URLEncoding, padSaltOnly: true},
		{name: "padded URL", encoding: base64.URLEncoding},
		{name: "raw standard", encoding: base64.RawStdEncoding},
		{name: "padded standard", encoding: base64.StdEncoding},
		{name: "quoted padded URL", encoding: base64.URLEncoding, quoted: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			headers := make(map[string]string)
			for header, value := range original {
				name, raw, _ := strings.Cut(value, "=")
				decoded, err := b64.DecodeString(raw)
				if err != nil {
					t.Fatal(err)
				}
				encoding := test.encoding
				if test.padSaltOnly && name == "dh" {
					encoding = base64.RawURLEncoding
				}
				encoded := encoding.EncodeToString(decoded)
				if test.quoted {
					headers[header] = name + ` = "` + encoded + `" ; keyid=test`
				} else {
					headers[header] = name + "=" + encoded
				}
			}
			got, err := decryptAESGCM(encrypted, headers, private, auth)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, want) {
				t.Fatalf("plaintext = %q", got)
			}
		})
	}
}

func TestDecodePushHeaderBase64RejectsMalformedInput(t *testing.T) {
	for _, value := range []string{"!not-base64", "AA=", "AA===", "AA==extra", "A", "AB==", `"AA==`} {
		t.Run(value, func(t *testing.T) {
			if _, err := decodePushHeaderBase64(value); err == nil {
				t.Fatal("malformed Base64 accepted")
			}
		})
	}
	// Exercise both URL-safe and standard alphabets, including their padding.
	want := []byte{0xfb, 0xff, 0xef, 0xfa}
	for _, encoding := range []*base64.Encoding{base64.RawURLEncoding, base64.URLEncoding, base64.RawStdEncoding, base64.StdEncoding} {
		got, err := decodePushHeaderBase64(encoding.EncodeToString(want))
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("valid Base64 rejected: %v", err)
		}
	}
}
